// Package precios: módulo `precios` de la migración (06-precios-promociones
// T9, design §8; ADR-017). Planifica las listas de precios de cada tenant
// desde el legado, las carga en la BD de Precios (rol de la app con RLS,
// upsert por legacy_ref), pide un PreciosSnapshot por tenant y verifica el
// resultado cotizando con el motor de la v2 (--verificar).
//
// Reglas (design §8; preguntas.md R454, R262 y R492–R499):
//   - Los productos y unidades que se migran los decide el plan de catalogo
//     (mismas exclusiones); aquí solo se les pone precio.
//   - Lista "General": predeterminada, con IGV, deriva por factor (TRUNCAR_2).
//     Un ítem por fila con almacen_id = 0. En la unidad base, si la fila no
//     tiene precio se usa productos.precio_unidad; si difieren, gana la fila
//     (con aviso).
//   - Lista "Establecimiento <nombre>" por almacén con precios propios, con
//     IGV y SIN derivar: el legado deriva siempre del precio general.
//   - Las dos rigen desde la primera venta migrada, como el IGV (R244).
//   - Muestra: las 10 últimas ventas emitidas de cada empresa cuyas líneas se
//     migraron. El ICBPER no se compara: el legado lo cobra por venta.
package precios

import (
	"cmp"
	"fmt"
	"math"
	"math/big"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/sygns13/sisventas-v2-migracion-datos/internal/catalogo"
	"github.com/sygns13/sisventas-v2-migracion-datos/internal/legado"
)

const (
	// RefGeneral: legacy_ref de la lista predeterminada.
	RefGeneral = "general"
	// NombreGeneral de la lista predeterminada.
	NombreGeneral = "General"
	// TamanoMuestra: ventas por empresa que se vuelven a cotizar.
	TamanoMuestra = 10

	refAlmacen     = "almacen:"
	prefijoNombre  = "Establecimiento "
	maxNombreLista = 150 // MAX_NOMBRE del servicio
	formatoFecha   = "2006-01-02"
)

// Motivos de exclusión propios (los demás son los de catalogo).
const (
	MotivoSinPrecio        = "sin precio: la v2 lo deriva de la unidad base"
	MotivoSinPrecioAlmacen = "sin precio en el almacén: rige el general"
	MotivoPrecioInvalido   = "precio negativo o fuera de rango"
	MotivoAlmacen          = "almacén no migrado"
)

// ItemPlan: precio propio de una unidad en una lista.
type ItemPlan struct {
	DetalleID  int64  `json:"legacy_detalle_id"`        // fila de la que sale el precio
	UnidadID   int64  `json:"legacy_detalle_unidad_id"` // fila del almacén 0: legacy_id de la unidad de venta en la v2
	ProductoID int64  `json:"legacy_producto_id"`
	Valor      string `json:"valor"`
	Activo     bool   `json:"activo"` // producto y unidad: solo esos se pueden cotizar
}

// ListaPlan: lista a cargar, con sus ítems.
type ListaPlan struct {
	Ref              string     `json:"legacy_ref"`
	Nombre           string     `json:"nombre"`
	AlmacenID        *int64     `json:"legacy_almacen_id"` // nil = General
	Predeterminada   bool       `json:"predeterminada"`
	DerivarPorFactor bool       `json:"derivar_por_factor"`
	VigenteDesde     string     `json:"vigente_desde"`
	Items            []ItemPlan `json:"items"`
}

// Derivado: unidad cuyo precio derivado por factor da otro valor en la v2,
// porque el legado lo calculaba en double (R262).
type Derivado struct {
	ProductoID int64  `json:"legacy_producto_id"`
	Producto   string `json:"producto"`
	Unidad     string `json:"unidad"`
	Factor     string `json:"factor"`
	PrecioBase string `json:"precio_base"`
	Legado     string `json:"legado"`
	V2         string `json:"v2"`
	EnV2       bool   `json:"unidad_en_v2"` // falso: hay que crear la unidad en Catálogo para venderla
}

// LineaMuestra: línea de una venta legada, lista para cotizar.
type LineaMuestra struct {
	LegacyID    int64  `json:"legacy_id"`
	ProductoID  int64  `json:"legacy_producto_id"`
	UnidadID    int64  `json:"legacy_detalle_unidad_id"`
	Cantidad    string `json:"cantidad"`
	Porcentaje  string `json:"descuento_porcentaje,omitempty"`
	Monto       string `json:"descuento_monto,omitempty"`
	PrecioVenta string `json:"precio_venta"`
	PrecioLista string `json:"precio_lista"` // el migrado que rige en ese almacén
	Total       string `json:"total"`
}

// VentaMuestra: venta legada que se vuelve a cotizar, con lo que debe dar.
type VentaMuestra struct {
	LegacyID  int64          `json:"legacy_id"`
	Fecha     string         `json:"fecha"`
	AlmacenID int64          `json:"legacy_almacen_id"`
	Base      string         `json:"base"`
	IGV       string         `json:"igv"`
	ISC       string         `json:"isc"`
	Total     string         `json:"total"` // sin ICBPER
	Lineas    []LineaMuestra `json:"lineas"`
}

// EmpresaPlan: los precios de un tenant.
type EmpresaPlan struct {
	LegacyID     int64          `json:"legacy_empresa_id"`
	Listas       []ListaPlan    `json:"listas"` // General primero
	OrigenFecha  string         `json:"origen_vigente_desde"`
	BasesActivas []int64        `json:"legacy_detalles_base_activos"` // deben tener precio en General
	Muestra      []VentaMuestra `json:"ventas_de_muestra"`
	Derivables   int            `json:"unidades_derivables"` // que el legado vendía con precio derivado
	Derivados    []Derivado     `json:"derivados_con_diferencia"`
}

// Conteo de detalle_unidad_productos: Leidas = Migradas + Excluidas.
type Conteo struct {
	Leidas    int `json:"leidas"`
	Migradas  int `json:"migradas"`
	Excluidas int `json:"excluidas"`
}

// Plan de carga (puro: no toca nada).
type Plan struct {
	Empresas  []EmpresaPlan       `json:"empresas"`
	Excluidos []catalogo.Excluido `json:"excluidos"`
	Avisos    []catalogo.Aviso    `json:"avisos"`
	Bloqueos  []string            `json:"bloqueos"` // los del mapeo de unidades: no vacío = no se carga
	Conteo    Conteo              `json:"conteo"`
}

type planificador struct {
	p         *Plan
	d         legado.DatosPrecios
	hoy       time.Time
	almacenes map[int64]legado.Almacen
	unidades  map[int64]legado.Unidad
}

// Planificar arma el plan. cat es el plan de catalogo sobre los mismos datos.
// hoy: fecha de la corrida (último recurso para vigente_desde).
func Planificar(d legado.DatosPrecios, cat catalogo.Plan, hoy time.Time) Plan {
	p := Plan{Empresas: []EmpresaPlan{}, Excluidos: []catalogo.Excluido{}, Avisos: []catalogo.Aviso{},
		Bloqueos: slices.Clone(cat.Bloqueos), Conteo: Conteo{Leidas: len(d.Catalogo.Detalles)}}
	pl := &planificador{p: &p, d: d, hoy: hoy, almacenes: map[int64]legado.Almacen{}, unidades: map[int64]legado.Unidad{}}
	for _, a := range d.Almacenes {
		pl.almacenes[a.ID] = a
	}
	for _, u := range d.Catalogo.Unidades {
		pl.unidades[u.ID] = u
	}
	for _, x := range cat.Excluidos {
		if x.Tabla == catalogo.TablaDetalles {
			pl.excluir(x.LegacyID, x.Motivo, x.Detalle)
		}
	}
	for _, e := range cat.Empresas {
		p.Empresas = append(p.Empresas, pl.empresa(e))
	}
	slices.SortStableFunc(p.Excluidos, func(a, b catalogo.Excluido) int { return cmp.Compare(a.LegacyID, b.LegacyID) })
	return p
}

func (pl *planificador) excluir(id int64, motivo, detalle string) {
	pl.p.Conteo.Excluidas++
	pl.p.Excluidos = append(pl.p.Excluidos, catalogo.Excluido{Tabla: catalogo.TablaDetalles, LegacyID: id, Motivo: motivo, Detalle: detalle})
}

func (pl *planificador) avisar(tabla string, id int64, format string, args ...any) {
	pl.p.Avisos = append(pl.p.Avisos, catalogo.Aviso{Tabla: tabla, LegacyID: id, Nota: fmt.Sprintf(format, args...)})
}

func (pl *planificador) empresa(e catalogo.EmpresaPlan) EmpresaPlan {
	desde, origen := pl.vigencia(e.LegacyID)
	general := ListaPlan{Ref: RefGeneral, Nombre: NombreGeneral, Predeterminada: true, DerivarPorFactor: true, VigenteDesde: desde, Items: []ItemPlan{}}
	out := EmpresaPlan{LegacyID: e.LegacyID, OrigenFecha: origen, BasesActivas: []int64{}, Muestra: []VentaMuestra{}, Derivados: []Derivado{}}
	unidades := map[int64]ItemPlan{} // fila del almacén 0 → unidad de venta
	for _, p := range e.Productos {
		for _, u := range p.Unidades {
			it := ItemPlan{DetalleID: u.LegacyID, UnidadID: u.LegacyID, ProductoID: p.LegacyID, Activo: p.Activo && u.Activo}
			unidades[u.LegacyID] = it
			if u.EsBase && p.Activo {
				out.BasesActivas = append(out.BasesActivas, u.LegacyID)
			}
			if v, motivo := pl.precioGeneral(p, u); motivo != "" {
				pl.excluir(u.LegacyID, motivo, p.Nombre)
			} else {
				it.Valor = v
				general.Items = append(general.Items, it)
				pl.p.Conteo.Migradas++
			}
		}
		pl.derivados(e.LegacyID, p, &out)
	}
	out.Listas = append([]ListaPlan{general}, pl.porAlmacen(e, desde, unidades)...)
	pl.muestra(e, &out)
	return out
}

func (pl *planificador) vigencia(empresa int64) (string, string) {
	var creada *time.Time
	for _, e := range pl.d.Empresas {
		if e.ID == empresa {
			creada = e.CreadoEn
		}
	}
	f, origen := legado.InicioVigencia(pl.d.PrimeraVenta, empresa, creada, pl.hoy)
	if origen == legado.OrigenCorrida {
		pl.avisar("empresas", empresa, "sin ventas ni created_at: las listas rigen desde la fecha de la corrida")
	}
	return f.Format(formatoFecha), origen
}

// precioGeneral de una unidad: el de su fila; la base, sin él, el del producto.
func (pl *planificador) precioGeneral(p catalogo.ProductoPlan, u catalogo.UnidadVentaPlan) (valor, motivo string) {
	fila, producto := pl.d.PrecioDetalle[u.LegacyID], pl.d.PrecioProducto[p.LegacyID]
	switch {
	case fila == nil && !u.EsBase:
		return "", MotivoSinPrecio
	case fila == nil && producto == nil:
		pl.avisar(catalogo.TablaProductos, p.LegacyID, "sin precio en la unidad base ni en el producto")
		return "", MotivoSinPrecio
	case fila == nil:
		pl.avisar(catalogo.TablaDetalles, u.LegacyID, "unidad base sin precio: se usa productos.precio_unidad")
		fila = producto
	case u.EsBase && producto != nil && *producto != *fila:
		pl.avisar(catalogo.TablaDetalles, u.LegacyID, "precio de la unidad base %v distinto de productos.precio_unidad %v: se usa el primero", *fila, *producto)
	}
	return pl.valor(u.LegacyID, fila)
}

func (pl *planificador) valor(detalle int64, f *float64) (valor, motivo string) {
	v, exacto := legado.Decimal(f)
	switch {
	case v == "":
		return "", MotivoPrecioInvalido
	case v == "0":
		pl.avisar(catalogo.TablaDetalles, detalle, "precio 0")
	case !exacto:
		pl.avisar(catalogo.TablaDetalles, detalle, "precio redondeado a 6 decimales: %s", v)
	}
	return v, ""
}

// porAlmacen: una lista por almacén con precios propios, en orden de almacén.
func (pl *planificador) porAlmacen(e catalogo.EmpresaPlan, desde string, unidades map[int64]ItemPlan) []ListaPlan {
	items := map[int64][]ItemPlan{}
	for _, x := range e.DetallesAlmacen {
		it := unidades[x.GeneralID]
		detalle := fmt.Sprintf("producto %d, almacén %d", it.ProductoID, x.AlmacenID)
		a, hay := pl.almacenes[x.AlmacenID]
		if !hay || es(a.Borrado, 1) || a.EmpresaID == nil || *a.EmpresaID != e.LegacyID {
			pl.excluir(x.LegacyID, MotivoAlmacen, detalle)
			continue
		}
		f := pl.d.PrecioDetalle[x.LegacyID]
		if f == nil {
			pl.excluir(x.LegacyID, MotivoSinPrecioAlmacen, detalle)
			continue
		}
		v, motivo := pl.valor(x.LegacyID, f)
		if motivo != "" {
			pl.excluir(x.LegacyID, motivo, detalle)
			continue
		}
		it.DetalleID, it.Valor = x.LegacyID, v
		items[x.AlmacenID] = append(items[x.AlmacenID], it)
		pl.p.Conteo.Migradas++
	}
	ids := make([]int64, 0, len(items))
	for id := range items {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	usados := map[string]bool{strings.ToLower(NombreGeneral): true}
	var out []ListaPlan
	for _, id := range ids {
		a := pl.almacenes[id]
		sufijo := strconv.FormatInt(id, 10)
		nombre := recortar(strings.TrimSpace(prefijoNombre+a.Nombre), maxNombreLista)
		if usados[strings.ToLower(nombre)] {
			nombre = recortar(nombre, maxNombreLista-len(sufijo)-1) + "-" + sufijo
			pl.avisar("almacens", id, "nombre repetido en la empresa: la lista se llama %q", nombre)
		}
		usados[strings.ToLower(nombre)] = true
		if !es(a.Borrado, 0) || !es(a.Activo, 1) { // R171
			pl.avisar("almacens", id, "el establecimiento queda inactivo en la v2: su lista se migra igual")
		}
		out = append(out, ListaPlan{Ref: refAlmacen + sufijo, Nombre: nombre, AlmacenID: &id, VigenteDesde: desde, Items: items[id]})
	}
	return out
}

// derivados cuenta las unidades de la empresa que el legado vendía sin precio
// propio (ProductoMapper.xml:1133) y anota las que en decimal dan otro precio.
func (pl *planificador) derivados(empresa int64, p catalogo.ProductoPlan, out *EmpresaPlan) {
	base := pl.d.PrecioProducto[p.LegacyID]
	exacta, _ := legado.Decimal(base)
	if exacta == "" {
		return
	}
	for _, u := range pl.d.Catalogo.Unidades {
		if u.EmpresaID == nil || *u.EmpresaID != empresa || es(u.Borrado, 1) || !es(u.Activo, 1) {
			continue
		}
		factor, _ := legado.Decimal(u.Cantidad)
		i := slices.IndexFunc(p.Unidades, func(v catalogo.UnidadVentaPlan) bool { return v.UnidadID == u.ID })
		if factor == "" || i >= 0 && pl.d.PrecioDetalle[p.Unidades[i].LegacyID] != nil {
			continue
		}
		out.Derivables++
		x := Derivado{ProductoID: p.LegacyID, Producto: p.Nombre, Unidad: u.Nombre, Factor: factor, PrecioBase: exacta,
			Legado: TruncarDouble(*base, *u.Cantidad), V2: truncar(exacta, factor), EnV2: i >= 0}
		if x.Legado != x.V2 {
			out.Derivados = append(out.Derivados, x)
		}
	}
}

// TruncarDouble: TRUNCATE(precio × factor, 2) de MySQL con doubles.
func TruncarDouble(precio, factor float64) string {
	return strconv.FormatFloat(math.Floor(precio*factor*100)/100, 'f', 2, 64)
}

// truncar: precio × factor exacto, truncado a 2 decimales (TRUNCAR_2).
func truncar(precio, factor string) string {
	r := new(big.Rat).Mul(rat(precio), rat(factor))
	n := new(big.Int).Mul(r.Num(), big.NewInt(100))
	return new(big.Rat).SetFrac(n.Quo(n, r.Denom()), big.NewInt(100)).FloatString(2)
}

// muestra elige las últimas ventas emitidas cuyas líneas y almacén se migran.
func (pl *planificador) muestra(e catalogo.EmpresaPlan, out *EmpresaPlan) {
	precios := map[string]map[int64]string{}
	for _, l := range out.Listas {
		precios[l.Ref] = map[int64]string{}
		for _, it := range l.Items {
			precios[l.Ref][it.UnidadID] = it.Valor
		}
	}
	for _, v := range slices.Backward(pl.d.Ventas) {
		if len(out.Muestra) == TamanoMuestra {
			return
		}
		a, hay := pl.almacenes[v.AlmacenID]
		if v.EmpresaID != e.LegacyID {
			continue
		}
		if len(v.Lineas) == 0 || !hay || es(a.Borrado, 1) {
			pl.avisar("ventas", v.ID, "fuera de la muestra: sin líneas o de un almacén no migrado")
			continue
		}
		m := VentaMuestra{LegacyID: v.ID, Fecha: v.Fecha.Format(formatoFecha), AlmacenID: v.AlmacenID,
			Base: soles(v.Inafecto + v.Exonerado + v.Afecto), IGV: soles(v.IGV), ISC: soles(v.ISC), Total: soles(v.Total - v.ICBPER)}
		for _, l := range v.Lineas {
			u := pl.unidadVendida(e, l)
			if u == 0 {
				pl.avisar("ventas", v.ID, "fuera de la muestra: el producto %d (%s) no se migra o está inactivo", l.ProductoID, l.Unidad)
				break
			}
			x := LineaMuestra{LegacyID: l.ID, ProductoID: l.ProductoID, UnidadID: u, Total: soles(l.Total)}
			x.Cantidad, _ = legado.Decimal(&l.Cantidad)
			x.PrecioVenta, _ = legado.Decimal(&l.Precio)
			if d, _ := legado.Decimal(&l.Descuento); d != "" && d != "0" {
				if l.TipoDescuento == legado.DescuentoFijo {
					x.Monto = d
				} else {
					x.Porcentaje = d
				}
			}
			if propio, ok := precios[refAlmacen+strconv.FormatInt(v.AlmacenID, 10)][u]; ok {
				x.PrecioLista = propio
			} else {
				x.PrecioLista = precios[RefGeneral][u]
			}
			m.Lineas = append(m.Lineas, x)
		}
		if len(m.Lineas) == len(v.Lineas) {
			out.Muestra = append(out.Muestra, m)
		}
	}
}

// unidadVendida: la unidad de venta migrada de una línea, activa; 0 si no hay.
// La línea del legado no guarda el id de la unidad: se busca por nombre y factor.
func (pl *planificador) unidadVendida(e catalogo.EmpresaPlan, l legado.LineaVenta) int64 {
	factor, _ := legado.Decimal(&l.Factor)
	for _, p := range e.Productos {
		if p.LegacyID != l.ProductoID || !p.Activo {
			continue
		}
		for _, u := range p.Unidades {
			if u.Activo && u.Factor == factor && pl.unidades[u.UnidadID].Nombre == l.Unidad {
				return u.LegacyID
			}
		}
	}
	return 0
}

func es(v *int, n int) bool { return v != nil && *v == n }

// soles: importe del legado con 2 decimales.
func soles(f float64) string { return strconv.FormatFloat(f, 'f', 2, 64) }

// rat: decimal ya validado; uno mal formado vale 0.
func rat(s string) *big.Rat {
	if r, ok := new(big.Rat).SetString(s); ok {
		return r
	}
	return new(big.Rat)
}

func recortar(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	return strings.TrimSpace(string([]rune(s)[:n]))
}
