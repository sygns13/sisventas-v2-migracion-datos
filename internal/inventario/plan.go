// Package inventario: módulo `inventario` de la migración (07-inventario T9,
// design §8; ADR-017). Planifica desde el legado las existencias, los lotes,
// el kardex y los costos de cada tenant, los carga en la BD de Inventario (rol
// de la app con RLS), pide un InventarioSnapshot por tenant y verifica el
// resultado (--verificar).
//
// Reglas (design §8; preguntas.md §0 de 07 T9, R173, R593 y R596):
//   - Los productos y unidades los decide el plan de catalogo (mismas
//     exclusiones). Lo de un almacén borrado no se migra: no existe en la v2
//     (R171); lo de uno inactivo sí (R173).
//   - stocks → existencias, sumadas por producto y almacén. Negativo → 0.
//   - lotes: activo = 1 con su cantidad; los demás (compra sin recibir, INV-08)
//     inactivos y en 0. Código repetido → "nombre (id legado)". borrado = 1 no
//     se migra: sus movimientos quedan sin lote.
//   - Producto con lotes: manda el stock. Si los lotes suman menos, un lote
//     AJUSTE-MIGRACION con la diferencia; si suman más, la empresa no se carga
//     (P-INV-07).
//   - retiro_entrada_productos → documentos INGRESO_LIBRE o RETIRO de origen
//     LEGADO, sin costo, a la hora de created_at: fecha + hora falla de 00:00 a
//     05:00 (marca el día anterior) y solo se usa si created_at es NULL.
//   - INICIAL = stock − historial, al final: el legado no registraba ventas ni
//     compras en su kardex. Así los movimientos suman el físico.
//   - Costos sin IGV (R623): los del legado lo incluyen (08 design §8). El de
//     reposición es el general de cada unidad; el promedio inicial, el de la
//     unidad base en ese almacén o, si no tiene, el general.
package inventario

import (
	"cmp"
	"fmt"
	"maps"
	"math/big"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/sygns13/sisventas-v2-migracion-datos/internal/catalogo"
	"github.com/sygns13/sisventas-v2-migracion-datos/internal/legado"
	"github.com/sygns13/sisventas-v2-migracion-datos/internal/organizacion"
)

// Tablas del informe.
const (
	TablaStocks   = "stocks"
	TablaLotes    = "lotes"
	TablaRetiros  = "retiro_entrada_productos"
	TablaDetalles = catalogo.TablaDetalles // costos
)

// Tablas en el orden del informe.
var Tablas = []string{TablaStocks, TablaLotes, TablaRetiros, TablaDetalles}

// Motivos de exclusión propios (los demás son los de catalogo).
const (
	MotivoBorrado       = catalogo.MotivoBorrado
	MotivoProducto      = catalogo.MotivoProductoNoMigrado
	MotivoAlmacen       = "almacén no migrado"
	MotivoSinLotes      = "el producto no trabaja con lotes"
	MotivoCantidad      = "cantidad 0, negativa o inválida"
	MotivoTipo          = "tipo distinto de 0 y 1"
	MotivoSinFecha      = "sin created_at ni fecha y hora válidas"
	MotivoSinCosto      = "sin costo"
	MotivoCostoInvalido = "costo negativo o fuera de rango"
	MotivoCostoAlmacen  = "costo por almacén: el de reposición es uno por unidad"
	MotivoSinExistencia = "costo de un almacén sin existencia del producto"
)

const (
	// CodigoAjuste: lote con el stock que los lotes del legado no explican.
	CodigoAjuste = "AJUSTE-MIGRACION"
	// MotivoInicial: texto del documento INICIAL.
	MotivoInicial = "Migración: stock del legado menos sus movimientos registrados (ventas y compras sin kardex)"

	docIngreso, docRetiro, docInicial = "INGRESO_LIBRE", "RETIRO", "INICIAL"

	codigoMotivo    = "OTRO" // R597: exige texto
	sinMotivo       = "Sin motivo en el legado"
	maxCodigoLote   = 60  // maxCodigoLote del servicio
	maxMotivo       = 300 // maxMotivo del servicio
	afectacionGrava = "10"
)

// lima: UTC−5 todo el año (ADR-012), como en el servicio.
var lima = time.FixedZone("America/Lima", -5*60*60)

// ExistenciaPlan: stock de un producto en un almacén.
type ExistenciaPlan struct {
	ProductoID    int64  `json:"legacy_producto_id"`
	AlmacenID     int64  `json:"legacy_almacen_id"`
	ControlaLotes bool   `json:"controla_lotes"`
	StockLegado   string `json:"stock_legado"` // suma de sus filas, tal cual
	Fisico        string `json:"fisico"`
	CostoPromedio string `json:"costo_promedio,omitempty"` // sin IGV; "" = NULL
}

// LotePlan: lote a cargar. LegacyID 0 = AJUSTE-MIGRACION.
type LotePlan struct {
	LegacyID         int64  `json:"legacy_id"`
	ProductoID       int64  `json:"legacy_producto_id"`
	AlmacenID        int64  `json:"legacy_almacen_id"`
	Codigo           string `json:"codigo"`
	Nombre           string `json:"nombre_legado"`
	FechaIngreso     string `json:"fecha_ingreso,omitempty"` // "" = la de la carga
	FechaVencimiento string `json:"fecha_vencimiento,omitempty"`
	Fisico           string `json:"fisico"`
	SinRecibir       string `json:"cantidad_sin_recibir,omitempty"` // lote inactivo: lo resuelve 08
	Orden            int    `json:"orden"`
	Activo           bool   `json:"activo"`
}

// MovimientoPlan: línea del kardex. LegacyID 0 = INICIAL.
type MovimientoPlan struct {
	LegacyID   int64  `json:"legacy_id"`
	ProductoID int64  `json:"legacy_producto_id"`
	LoteID     int64  `json:"legacy_lote_id"` // 0 = sin lote
	Cantidad   string `json:"cantidad"`       // con signo
	Saldo      string `json:"saldo"`
	Costo      string `json:"costo,omitempty"` // "" = no se conoce
}

// DocumentoPlan: documento con sus movimientos.
type DocumentoPlan struct {
	Clave        string           `json:"clave"` // identifica el documento entre corridas
	Tipo         string           `json:"tipo"`
	AlmacenID    int64            `json:"legacy_almacen_id"`
	Motivo       string           `json:"motivo"`
	UsuarioID    int64            `json:"legacy_user_id"`          // 0 = la migración
	RegistradoEn *time.Time       `json:"registrado_en,omitempty"` // nil = al cargar (INICIAL)
	Movimientos  []MovimientoPlan `json:"movimientos"`
}

// CostoPlan: costo de reposición de una unidad de venta, sin IGV.
type CostoPlan struct {
	DetalleID  int64  `json:"legacy_detalle_id"` // legacy_id de la unidad en la v2
	ProductoID int64  `json:"legacy_producto_id"`
	ConIGV     string `json:"costo_legado"`
	Costo      string `json:"costo"`
}

// EmpresaPlan: el inventario de un tenant.
type EmpresaPlan struct {
	LegacyID    int64            `json:"legacy_empresa_id"`
	TasaIGV     string           `json:"tasa_igv"`
	Existencias []ExistenciaPlan `json:"existencias"`
	Lotes       []LotePlan       `json:"lotes"`
	Documentos  []DocumentoPlan  `json:"documentos"`
	Costos      []CostoPlan      `json:"costos_reposicion"`
	Bloqueos    []string         `json:"bloqueos"` // no vacío = esta empresa no se carga
}

// Conteo de una tabla: Leidas = Migradas + Excluidas.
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
	Bloqueos  []string            `json:"bloqueos"` // los del mapeo de unidades: no vacío = no se carga nada
	Conteos   map[string]*Conteo  `json:"conteos"`
}

// clave de una existencia.
type clave struct{ producto, almacen int64 }

func (a clave) comparar(b clave) int {
	return cmp.Or(cmp.Compare(a.producto, b.producto), cmp.Compare(a.almacen, b.almacen))
}

// empresa en construcción.
type empresa struct {
	EmpresaPlan
	cat         catalogo.EmpresaPlan
	stock       map[clave]*big.Rat
	filas       map[clave]int      // filas de stocks: más de una = duplicado
	lotes       map[int64]clave    // los migrados
	saldo       map[clave]*big.Rat // kardex
	ultimo      map[clave]time.Time
	sinLote     []string // movimientos cuyo lote no se migra
	otraFecha   int
	costoBase   map[int64]string // producto → costo general de la unidad base
	costoPropio map[clave]string
}

type producto struct {
	e *empresa
	p catalogo.ProductoPlan
}

type planificador struct {
	p         *Plan
	d         legado.DatosInventario
	almacenes map[int64]legado.Almacen
	productos map[int64]producto
	empresas  []*empresa
}

// Planificar arma el plan. cat es el plan de catalogo sobre los mismos datos.
func Planificar(d legado.DatosInventario, cat catalogo.Plan) Plan {
	p := Plan{Empresas: []EmpresaPlan{}, Excluidos: []catalogo.Excluido{}, Avisos: []catalogo.Aviso{},
		Bloqueos: slices.Clone(cat.Bloqueos), Conteos: map[string]*Conteo{}}
	for _, t := range Tablas {
		p.Conteos[t] = &Conteo{}
	}
	pl := &planificador{p: &p, d: d, almacenes: map[int64]legado.Almacen{}, productos: map[int64]producto{}}
	for _, a := range d.Almacenes {
		pl.almacenes[a.ID] = a
	}
	for _, c := range cat.Empresas {
		pct, valor, ok := organizacion.TasaIGV(d.Configs, c.LegacyID)
		if !ok {
			pl.avisar("configs", c.LegacyID, "igv_peru %q no válido: los costos se convierten con %s %%", valor, pct)
		}
		e := &empresa{EmpresaPlan: EmpresaPlan{LegacyID: c.LegacyID, TasaIGV: pct, Existencias: []ExistenciaPlan{}, Lotes: []LotePlan{},
			Documentos: []DocumentoPlan{}, Costos: []CostoPlan{}, Bloqueos: []string{}}, cat: c,
			stock: map[clave]*big.Rat{}, filas: map[clave]int{}, lotes: map[int64]clave{}, saldo: map[clave]*big.Rat{},
			ultimo: map[clave]time.Time{}, costoBase: map[int64]string{}, costoPropio: map[clave]string{}}
		for _, x := range c.Productos {
			pl.productos[x.LegacyID] = producto{e, x}
		}
		pl.empresas = append(pl.empresas, e)
	}
	pl.stocks()
	pl.lotes()
	pl.retiros()
	for _, x := range cat.Excluidos {
		if x.Tabla == TablaDetalles {
			pl.excluir(TablaDetalles, x.LegacyID, x.Motivo, x.Detalle)
		}
	}
	p.Conteos[TablaDetalles].Leidas = len(d.Catalogo.Detalles)
	for _, e := range pl.empresas {
		pl.cerrar(e)
		p.Empresas = append(p.Empresas, e.EmpresaPlan)
	}
	slices.SortStableFunc(p.Excluidos, func(a, b catalogo.Excluido) int {
		return cmp.Or(cmp.Compare(slices.Index(Tablas, a.Tabla), slices.Index(Tablas, b.Tabla)), cmp.Compare(a.LegacyID, b.LegacyID))
	})
	return p
}

func (pl *planificador) excluir(tabla string, id int64, motivo, detalle string) {
	pl.p.Conteos[tabla].Excluidas++
	pl.p.Excluidos = append(pl.p.Excluidos, catalogo.Excluido{Tabla: tabla, LegacyID: id, Motivo: motivo, Detalle: detalle})
}

func (pl *planificador) avisar(tabla string, id int64, format string, args ...any) {
	pl.p.Avisos = append(pl.p.Avisos, catalogo.Aviso{Tabla: tabla, LegacyID: id, Nota: fmt.Sprintf(format, args...)})
}

func (e *empresa) bloquear(format string, args ...any) {
	e.Bloqueos = append(e.Bloqueos, fmt.Sprintf(format, args...))
}

// ubicar una fila en su producto y almacén, o el motivo para excluirla.
func (pl *planificador) ubicar(borrado *int, productoID, almacenID *int64) (producto, clave, string) {
	if es(borrado, 1) {
		return producto{}, clave{}, MotivoBorrado
	}
	if productoID == nil {
		return producto{}, clave{}, MotivoProducto
	}
	p, ok := pl.productos[*productoID]
	if !ok {
		return producto{}, clave{}, MotivoProducto
	}
	if almacenID == nil {
		return producto{}, clave{}, MotivoAlmacen
	}
	a, ok := pl.almacenes[*almacenID]
	if !ok || es(a.Borrado, 1) || a.EmpresaID == nil || *a.EmpresaID != p.e.LegacyID {
		return producto{}, clave{}, MotivoAlmacen
	}
	return p, clave{*productoID, *almacenID}, ""
}

func (pl *planificador) stocks() {
	for _, s := range pl.d.Stocks {
		pl.p.Conteos[TablaStocks].Leidas++
		p, k, motivo := pl.ubicar(s.Borrado, s.ProductoID, s.AlmacenID)
		if motivo != "" {
			pl.excluir(TablaStocks, s.ID, motivo, donde(s.ProductoID, s.AlmacenID, s.Cantidad))
			continue
		}
		pl.p.Conteos[TablaStocks].Migradas++
		v, ok := pl.cantidad(TablaStocks, s.ID, s.Cantidad)
		if !ok {
			p.e.bloquear("stock %d: cantidad fuera de rango", s.ID)
			continue
		}
		p.e.stock[k] = suma(p.e.stock[k], v)
		p.e.filas[k]++
	}
}

func (pl *planificador) lotes() {
	for _, l := range pl.d.Lotes {
		pl.p.Conteos[TablaLotes].Leidas++
		p, k, motivo := pl.ubicar(l.Borrado, l.ProductoID, l.AlmacenID)
		if motivo == "" && !p.p.ControlaLotes {
			motivo = MotivoSinLotes
		}
		if motivo != "" {
			pl.excluir(TablaLotes, l.ID, motivo, fmt.Sprintf("%q, %s", l.Nombre, donde(l.ProductoID, l.AlmacenID, l.Cantidad)))
			continue
		}
		pl.p.Conteos[TablaLotes].Migradas++
		p.e.lotes[l.ID] = k
		x := LotePlan{LegacyID: l.ID, ProductoID: k.producto, AlmacenID: k.almacen, Nombre: l.Nombre, Fisico: "0", Activo: es(l.Activo, 1)}
		v, ok := pl.cantidad(TablaLotes, l.ID, l.Cantidad)
		switch {
		case !ok || v.Sign() < 0:
			p.e.bloquear("lote %d (%s): cantidad negativa o fuera de rango", l.ID, l.Nombre)
		case x.Activo:
			x.Fisico = texto(v)
		default:
			x.SinRecibir = texto(v)
			pl.avisar(TablaLotes, l.ID, "%q no está activo: se migra inactivo y en 0 (tenía %s; compra sin recibir, lo resuelve 08)", l.Nombre, x.SinRecibir)
		}
		if l.FechaIngreso == nil {
			p.e.bloquear("lote %d (%s): sin fecha de ingreso", l.ID, l.Nombre)
		} else {
			x.FechaIngreso = l.FechaIngreso.Format(time.DateOnly)
			if l.FechaIngreso.Year() < 1900 {
				pl.avisar(TablaLotes, l.ID, "fecha de ingreso %s: se migra igual", x.FechaIngreso)
			}
		}
		if l.FechaVencimiento != nil && !es(l.ActivoVencimiento, 0) {
			x.FechaVencimiento = l.FechaVencimiento.Format(time.DateOnly)
		}
		if l.Orden != nil {
			x.Orden = *l.Orden
		}
		p.e.Lotes = append(p.e.Lotes, x)
	}
}

// retiros arma los documentos del kardex histórico, en orden de registro. Las
// filas del mismo instante, usuario, almacén, tipo y motivo van en un documento.
func (pl *planificador) retiros() {
	type fila struct {
		legado.Retiro
		registrado time.Time
	}
	filas := make([]fila, 0, len(pl.d.Retiros))
	for _, r := range pl.d.Retiros {
		pl.p.Conteos[TablaRetiros].Leidas++
		_, _, motivo := pl.ubicar(r.Borrado, r.ProductoID, r.AlmacenID)
		v, exacto := legado.Decimal(r.Cantidad)
		registrado, ok := registradoEn(r)
		switch {
		case motivo != "":
		case v == "" || v == "0":
			motivo = MotivoCantidad
		case !es(r.Tipo, 0) && !es(r.Tipo, 1):
			motivo = MotivoTipo
		case !ok:
			motivo = MotivoSinFecha
		}
		if motivo != "" {
			pl.excluir(TablaRetiros, r.ID, motivo, donde(r.ProductoID, r.AlmacenID, r.Cantidad))
			continue
		}
		if !exacto {
			pl.avisar(TablaRetiros, r.ID, "cantidad redondeada a 6 decimales: %s", v)
		}
		pl.p.Conteos[TablaRetiros].Migradas++
		filas = append(filas, fila{r, registrado})
	}
	slices.SortStableFunc(filas, func(a, b fila) int { return cmp.Or(a.registrado.Compare(b.registrado), cmp.Compare(a.ID, b.ID)) })
	for _, r := range filas {
		p, k, _ := pl.ubicar(r.Borrado, r.ProductoID, r.AlmacenID)
		e := p.e
		if r.Fecha != nil && r.Fecha.Format(time.DateOnly) != fechaLima(r.registrado) {
			e.otraFecha++
		}
		// El kardex se lee por (registrado_en, id): dos movimientos de la misma existencia no comparten instante.
		if u, hay := e.ultimo[k]; hay && !r.registrado.After(u) {
			r.registrado = u.Add(time.Microsecond)
		}
		e.ultimo[k] = r.registrado

		v, _ := legado.Decimal(r.Cantidad)
		cantidad, tipo := rat(v), docIngreso
		if es(r.Tipo, 0) {
			cantidad, tipo = cantidad.Neg(cantidad), docRetiro
		}
		e.saldo[k] = suma(e.saldo[k], cantidad)
		if e.saldo[k].Sign() < 0 {
			e.bloquear("movimiento %d: el saldo del producto %d en el almacén %d queda negativo", r.ID, k.producto, k.almacen)
		}
		m := MovimientoPlan{LegacyID: r.ID, ProductoID: k.producto, Cantidad: texto(cantidad), Saldo: texto(e.saldo[k])}
		if r.LoteID != nil && *r.LoteID != 0 {
			if e.lotes[*r.LoteID] == k {
				m.LoteID = *r.LoteID
			} else {
				e.sinLote = append(e.sinLote, strconv.FormatInt(r.ID, 10))
			}
		}
		d := DocumentoPlan{Clave: TablaRetiros + ":" + strconv.FormatInt(r.ID, 10), Tipo: tipo, AlmacenID: k.almacen,
			Motivo: cmp.Or(recortar(r.Motivo, maxMotivo), sinMotivo), RegistradoEn: &r.registrado, Movimientos: []MovimientoPlan{m}}
		if r.UserID != nil {
			d.UsuarioID = *r.UserID
		}
		if n := len(e.Documentos); n > 0 && mismoDocumento(e.Documentos[n-1], d) {
			e.Documentos[n-1].Movimientos = append(e.Documentos[n-1].Movimientos, m)
			continue
		}
		e.Documentos = append(e.Documentos, d)
	}
}

func mismoDocumento(a, b DocumentoPlan) bool {
	return a.RegistradoEn.Equal(*b.RegistradoEn) && a.UsuarioID == b.UsuarioID && a.AlmacenID == b.AlmacenID && a.Tipo == b.Tipo && a.Motivo == b.Motivo
}

// registradoEn: created_at o, si falta, fecha + hora de Lima.
func registradoEn(r legado.Retiro) (time.Time, bool) {
	if r.CreadoEn != nil {
		return r.CreadoEn.UTC(), true
	}
	if r.Fecha == nil {
		return time.Time{}, false
	}
	t, err := time.ParseInLocation(time.DateTime, r.Fecha.Format(time.DateOnly)+" "+r.Hora, lima)
	return t.UTC(), err == nil
}

func fechaLima(t time.Time) string { return t.In(lima).Format(time.DateOnly) }

// cerrar una empresa: costos, existencias, códigos de lote e INICIAL.
func (pl *planificador) cerrar(e *empresa) {
	claves := map[clave]bool{}
	for k := range e.stock {
		claves[k] = true
	}
	for k := range e.saldo {
		claves[k] = true
	}
	for _, k := range e.lotes {
		claves[k] = true
	}
	orden := slices.SortedFunc(maps.Keys(claves), clave.comparar)

	pl.costos(e, claves)
	porClave := map[clave][]LotePlan{}
	for _, l := range e.Lotes {
		k := clave{l.ProductoID, l.AlmacenID}
		porClave[k] = append(porClave[k], l)
	}
	e.Lotes = e.Lotes[:0]
	iniciales := map[int64][]MovimientoPlan{}
	for _, k := range orden {
		p := pl.productos[k.producto].p
		stock := suma(e.stock[k], new(big.Rat))
		fisico := stock
		if e.filas[k] > 1 {
			pl.avisar(TablaStocks, k.producto, "producto %d, almacén %d: %d filas de stock, sumadas", k.producto, k.almacen, e.filas[k])
		}
		if stock.Sign() < 0 {
			fisico = new(big.Rat)
			pl.avisar(TablaStocks, k.producto, "producto %d, almacén %d: stock %s, se migra en 0", k.producto, k.almacen, texto(stock))
		}
		x := ExistenciaPlan{ProductoID: k.producto, AlmacenID: k.almacen, ControlaLotes: p.ControlaLotes, StockLegado: texto(stock),
			Fisico: texto(fisico), CostoPromedio: cmp.Or(e.costoPropio[k], e.costoBase[k.producto])}
		e.Existencias = append(e.Existencias, x)
		if p.ControlaLotes {
			e.Lotes = append(e.Lotes, pl.lotesDe(e, k, porClave[k], fisico)...)
		}
		// El historial suma e.saldo; INICIAL lleva el kardex al físico.
		if dif := new(big.Rat).Sub(fisico, suma(e.saldo[k], new(big.Rat))); dif.Sign() != 0 {
			iniciales[k.almacen] = append(iniciales[k.almacen], MovimientoPlan{ProductoID: k.producto, Cantidad: texto(dif), Saldo: x.Fisico, Costo: x.CostoPromedio})
		}
	}
	for _, a := range slices.Sorted(maps.Keys(iniciales)) { // un documento por almacén
		e.Documentos = append(e.Documentos, DocumentoPlan{Clave: fmt.Sprintf("inicial:%d", a), Tipo: docInicial, AlmacenID: a,
			Motivo: MotivoInicial, Movimientos: iniciales[a]})
	}
	if len(e.sinLote) > 0 {
		pl.avisar(TablaRetiros, e.LegacyID, "empresa %d: %d movimientos de lotes no migrados quedan sin lote (%s)", e.LegacyID, len(e.sinLote), strings.Join(e.sinLote, ", "))
	}
	if e.otraFecha > 0 {
		pl.avisar(TablaRetiros, e.LegacyID, "empresa %d: %d movimientos con fecha distinta de la de created_at en Lima: rige created_at", e.LegacyID, e.otraFecha)
	}
}

// lotesDe un producto en un almacén: códigos únicos y suma igual al físico
// (P-INV-07).
func (pl *planificador) lotesDe(e *empresa, k clave, ls []LotePlan, fisico *big.Rat) []LotePlan {
	slices.SortStableFunc(ls, func(a, b LotePlan) int {
		if a.Activo != b.Activo { // los activos conservan el nombre
			if a.Activo {
				return -1
			}
			return 1
		}
		return cmp.Or(cmp.Compare(a.Orden, b.Orden), cmp.Compare(a.LegacyID, b.LegacyID))
	})
	usados := map[string]bool{strings.ToLower(CodigoAjuste): true}
	total, mayor := new(big.Rat), 0
	for i := range ls {
		l := &ls[i]
		sufijo := fmt.Sprintf(" (%d)", l.LegacyID)
		l.Codigo = recortar(cmp.Or(l.Nombre, "LOTE"+sufijo), maxCodigoLote)
		if usados[strings.ToLower(l.Codigo)] {
			l.Codigo = recortar(l.Nombre, maxCodigoLote-utf8.RuneCountInString(sufijo)) + sufijo
		}
		if l.Codigo != l.Nombre {
			pl.avisar(TablaLotes, l.LegacyID, "%q repetido, vacío o largo: el lote se llama %q", l.Nombre, l.Codigo)
		}
		usados[strings.ToLower(l.Codigo)] = true
		total.Add(total, rat(l.Fisico))
		mayor = max(mayor, l.Orden)
	}
	switch dif := new(big.Rat).Sub(fisico, total); dif.Sign() {
	case 1:
		ls = append(ls, LotePlan{ProductoID: k.producto, AlmacenID: k.almacen, Codigo: CodigoAjuste, Fisico: texto(dif), Orden: mayor + 1, Activo: true})
		pl.avisar(TablaLotes, k.producto, "producto %d, almacén %d: los lotes suman %s y el stock es %s; se crea %s con %s",
			k.producto, k.almacen, texto(total), texto(fisico), CodigoAjuste, texto(dif))
	case -1:
		e.bloquear("producto %d, almacén %d: los lotes activos suman %s y el stock es %s (P-INV-07)", k.producto, k.almacen, texto(total), texto(fisico))
	}
	slices.SortStableFunc(ls, func(a, b LotePlan) int { return cmp.Compare(a.Orden, b.Orden) })
	return ls
}

// costos de reposición (almacén 0) y propios de un almacén, sin IGV.
func (pl *planificador) costos(e *empresa, existencias map[clave]bool) {
	base := map[int64]catalogo.ProductoPlan{} // unidad base (almacén 0) → producto
	for _, p := range e.cat.Productos {
		for _, u := range p.Unidades {
			f := pl.d.CostoDetalle[u.LegacyID]
			if u.EsBase {
				base[u.LegacyID] = p
				if c := pl.d.CostoProducto[p.LegacyID]; f == nil && c != nil {
					f = c
					pl.avisar(TablaDetalles, u.LegacyID, "unidad base sin costo: se usa productos.precio_compra")
				} else if f != nil && c != nil && *f != *c {
					pl.avisar(TablaDetalles, u.LegacyID, "costo de la unidad base %v distinto de productos.precio_compra %v: se usa el primero", *f, *c)
				}
			}
			con, sin, motivo := pl.costo(u.LegacyID, f, p, e.TasaIGV)
			if motivo != "" {
				pl.excluir(TablaDetalles, u.LegacyID, motivo, p.Nombre)
				continue
			}
			pl.p.Conteos[TablaDetalles].Migradas++
			e.Costos = append(e.Costos, CostoPlan{DetalleID: u.LegacyID, ProductoID: p.LegacyID, ConIGV: con, Costo: sin})
			if u.EsBase {
				e.costoBase[p.LegacyID] = sin
			}
		}
	}
	for _, x := range e.cat.DetallesAlmacen {
		p, esBase := base[x.GeneralID]
		k := clave{p.LegacyID, x.AlmacenID}
		detalle := fmt.Sprintf("almacén %d, unidad %d", x.AlmacenID, x.GeneralID)
		if !esBase || !existencias[k] {
			motivo := MotivoCostoAlmacen
			if esBase {
				motivo = MotivoSinExistencia
			}
			pl.excluir(TablaDetalles, x.LegacyID, motivo, detalle)
			continue
		}
		_, sin, motivo := pl.costo(x.LegacyID, pl.d.CostoDetalle[x.LegacyID], p, e.TasaIGV)
		if motivo != "" {
			pl.excluir(TablaDetalles, x.LegacyID, motivo, detalle)
			continue
		}
		pl.p.Conteos[TablaDetalles].Migradas++
		e.costoPropio[k] = sin
		if sin != e.costoBase[k.producto] {
			pl.avisar(TablaDetalles, x.LegacyID, "producto %d, almacén %d: costo promedio %s, el propio del almacén (el general es %s)",
				k.producto, k.almacen, sin, e.costoBase[k.producto])
		}
	}
}

// costo del legado y su valor sin IGV: si el producto es gravado, se divide
// entre 1 + tasa.
func (pl *planificador) costo(detalle int64, f *float64, p catalogo.ProductoPlan, tasa string) (con, sin, motivo string) {
	if f == nil {
		return "", "", MotivoSinCosto
	}
	con, exacto := legado.Decimal(f)
	if con == "" {
		return "", "", MotivoCostoInvalido
	}
	if con == "0" || !exacto {
		pl.avisar(TablaDetalles, detalle, "costo 0 o redondeado a 6 decimales: %s", con)
	}
	v := rat(con)
	if p.AfectacionIGV == afectacionGrava {
		divisor := new(big.Rat).Add(big.NewRat(1, 1), new(big.Rat).Quo(rat(tasa), big.NewRat(100, 1)))
		v.Quo(v, divisor)
	}
	return con, texto(v), ""
}

// cantidad con signo de una fila; NULL = 0. ok = falso: no cabe en numeric(18,6).
func (pl *planificador) cantidad(tabla string, id int64, f *float64) (*big.Rat, bool) {
	if f == nil {
		return new(big.Rat), true
	}
	abs, negativo := *f, *f < 0
	if negativo {
		abs = -abs
	}
	s, exacto := legado.Decimal(&abs)
	if s == "" {
		return nil, false
	}
	if !exacto {
		pl.avisar(tabla, id, "cantidad redondeada a 6 decimales: %s", s)
	}
	v := rat(s)
	if negativo {
		v.Neg(v)
	}
	return v, true
}

func donde(producto, almacen *int64, cantidad *float64) string {
	f := func(v *int64) string {
		if v == nil {
			return "NULL"
		}
		return strconv.FormatInt(*v, 10)
	}
	c := "NULL"
	if cantidad != nil {
		c = strconv.FormatFloat(*cantidad, 'f', -1, 64)
	}
	return fmt.Sprintf("producto %s, almacén %s, cantidad %s", f(producto), f(almacen), c)
}

func es(v *int, n int) bool { return v != nil && *v == n }

// rat: decimal ya validado; uno mal formado vale 0.
func rat(s string) *big.Rat {
	if r, ok := new(big.Rat).SetString(s); ok {
		return r
	}
	return new(big.Rat)
}

// suma en un valor nuevo; a nil = 0.
func suma(a, b *big.Rat) *big.Rat {
	if a == nil {
		a = new(big.Rat)
	}
	return new(big.Rat).Add(a, b)
}

// texto: numeric(18,6) en su forma canónica, como trim_scale.
func texto(r *big.Rat) string {
	return strings.TrimSuffix(strings.TrimRight(r.FloatString(6), "0"), ".")
}

func recortar(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	return strings.TrimSpace(string([]rune(s)[:n]))
}
