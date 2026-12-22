// Package catalogo: módulo `catalogo` de la migración (04-catalogo T8, design
// §8; ADR-017). Planifica, desde el legado, los maestros, productos y
// unidades de venta de cada tenant; los carga en la BD de Catálogo (rol de la
// app con RLS, upsert por legacy_id), pide un CatalogoSnapshot por tenant y
// verifica el resultado (--verificar).
//
// Reglas (design §8; preguntas.md R357–R364):
//   - borrado = 1, empresa_id NULL o empresa inexistente → no se migra. Activo
//     solo con activo = 1. Todo lo excluido se lista con su motivo.
//   - tipo_productos → categorias. La de borrado = 2 ("GENERAL") se migra: la
//     categoría es obligatoria (R361).
//   - marcas y presentacions con borrado = 2 (valor por defecto del legado) no
//     se migran: sus productos quedan con marca o presentación NULL.
//   - unidads → unidades_medida según mapeos/unidades-sunat.csv, revisado por
//     el usuario (R357). Si el CSV no está completo, revisado y al día con el
//     legado, el plan trae Bloqueos y no se carga nada.
//   - productos: afecto_igv 1 → 10, 0 → 30, 2 → 20 (R359); ISC tipo 1 → 01
//     (tasa), 2 → 02 (monto) (R362); composicion → descripcion (R363). Precios
//     y costos son de 06 y 07 (R360).
//   - detalle_unidad_productos con almacen_id = 0 → producto_unidades, factor =
//     unidads.cantidad; la de factor 1 es la base (sin ella el producto no se
//     migra, CAT-R3). Con almacen_id ≠ 0 no crea unidades: solo entra al mapa,
//     para el precio por establecimiento de 06.
//   - Nombre, abreviatura o código repetido en la empresa (sin distinguir
//     mayúsculas) → sufijo -<id legado> (como R250); código de barras repetido
//     o igual al código de otro producto (CAT-R1, R340) → sin código de barras.
package catalogo

import (
	"cmp"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/sygns13/sisventas-v2-migracion-datos/internal/legado"
)

// Tablas del informe.
const (
	TablaCategorias     = "tipo_productos"
	TablaMarcas         = "marcas"
	TablaPresentaciones = "presentacions"
	TablaUnidades       = "unidads"
	TablaProductos      = "productos"
	TablaDetalles       = "detalle_unidad_productos"
)

// Motivos de exclusión.
const (
	MotivoBorrado           = "borrado = 1"
	MotivoSinEmpresa        = "empresa_id NULL"
	MotivoEmpresaNoMigrada  = "empresa inexistente o borrada"
	MotivoSinNombre         = "sin nombre"
	MotivoSinCodigo         = "sin código"
	MotivoPorDefecto        = "valor por defecto del legado (borrado = 2): los productos quedan sin él"
	MotivoMapeo             = "excluida en mapeos/unidades-sunat.csv"
	MotivoSinCategoria      = "categoría no migrada"
	MotivoAfectacion        = "afecto_igv sin equivalente en el catálogo 07"
	MotivoSinBase           = "sin unidad base (almacén 0, factor 1)"
	MotivoProductoNoMigrado = "producto no migrado"
	MotivoUnidadNoMigrada   = "unidad no migrada"
	MotivoSinFactor         = "unidad sin factor válido"
	MotivoSinAlmacen        = "almacen_id NULL"
	MotivoRepetida          = "unidad repetida en el producto (se usa la de menor id)"
	MotivoSinUnidadGeneral  = "fila por almacén de una unidad que el producto no tiene en el almacén 0"
)

// Largos máximos del dominio v2 (los del legado, R327): solo los puede
// superar un sufijo.
const (
	maxNombreMaestro  = 250
	maxNombreUnidad   = 200
	maxAbreviatura    = 45
	maxCodigoProducto = 200
	maxNombreProducto = 150
)

// afectaciones: afecto_igv → catálogo SUNAT 07 (Constantes.java:96-98, R359).
var afectaciones = map[int]string{1: "10", 0: "30", 2: "20"}

// Sistemas de ISC (catálogo SUNAT 08, R362).
const (
	iscAlValor = "01"
	iscFijo    = "02"
)

// Catalogo: referencias SUNAT de la BD destino.
type Catalogo struct {
	Unidades     map[string]bool // código 03 → activo
	Afectaciones map[string]bool // código 07
}

// MaestroPlan: categoría, marca o presentación a cargar.
type MaestroPlan struct {
	LegacyID int64  `json:"legacy_id"`
	Nombre   string `json:"nombre"`
	Activo   bool   `json:"activo"`
}

// UnidadPlan: unidad de medida a cargar.
type UnidadPlan struct {
	LegacyID       int64  `json:"legacy_id"`
	Nombre         string `json:"nombre"`
	Abreviatura    string `json:"abreviatura"`
	CodigoSunat    string `json:"codigo_sunat"`
	FactorSugerido string `json:"factor_sugerido,omitempty"` // "" = NULL
	Activo         bool   `json:"activo"`
}

// ProductoPlan: producto a cargar; los textos vacíos son NULL.
type ProductoPlan struct {
	LegacyID       int64             `json:"legacy_id"`
	Codigo         string            `json:"codigo"`
	Nombre         string            `json:"nombre"`
	Descripcion    string            `json:"descripcion,omitempty"`
	CategoriaID    int64             `json:"legacy_categoria_id"`
	MarcaID        *int64            `json:"legacy_marca_id"`
	PresentacionID *int64            `json:"legacy_presentacion_id"`
	AfectacionIGV  string            `json:"afectacion_igv"`
	ISCSistema     string            `json:"isc_sistema,omitempty"`
	ISCTasa        string            `json:"isc_tasa,omitempty"`
	ISCMonto       string            `json:"isc_monto,omitempty"`
	ControlaLotes  bool              `json:"controla_lotes"`
	StockMinimo    string            `json:"stock_minimo,omitempty"`
	Ubicacion      string            `json:"ubicacion,omitempty"`
	Activo         bool              `json:"activo"`
	Unidades       []UnidadVentaPlan `json:"unidades"`
}

// UnidadVentaPlan: unidad de venta (la base va primero).
type UnidadVentaPlan struct {
	LegacyID     int64  `json:"legacy_id"`
	UnidadID     int64  `json:"legacy_unidad_id"`
	Factor       string `json:"factor"`
	EsBase       bool   `json:"es_base"`
	CodigoBarras string `json:"codigo_barras,omitempty"`
	Activo       bool   `json:"activo"`
}

// DetalleAlmacen: fila por almacén; no crea nada en Catálogo, solo apunta a
// la unidad de venta que usará 06 para el precio de ese establecimiento.
type DetalleAlmacen struct {
	LegacyID     int64  `json:"legacy_id"`
	AlmacenID    int64  `json:"legacy_almacen_id"`
	GeneralID    int64  `json:"legacy_detalle_general_id"`
	CodigoUnidad string `json:"codigo_unidad,omitempty"` // no se migra: el código de barras no es por almacén
}

// EmpresaPlan: el catálogo de un tenant.
type EmpresaPlan struct {
	LegacyID        int64            `json:"legacy_empresa_id"`
	Categorias      []MaestroPlan    `json:"categorias"`
	Marcas          []MaestroPlan    `json:"marcas"`
	Presentaciones  []MaestroPlan    `json:"presentaciones"`
	Unidades        []UnidadPlan     `json:"unidades_medida"`
	Productos       []ProductoPlan   `json:"productos"`
	DetallesAlmacen []DetalleAlmacen `json:"detalles_por_almacen"`
}

// Excluido: fila del legado que no se migra.
type Excluido struct {
	Tabla    string `json:"tabla"`
	LegacyID int64  `json:"legacy_id"`
	Motivo   string `json:"motivo"`
	Detalle  string `json:"detalle,omitempty"`
}

// Aviso: fila migrada con un ajuste.
type Aviso struct {
	Tabla    string `json:"tabla"`
	LegacyID int64  `json:"legacy_id"`
	Nota     string `json:"nota"`
}

// Conteo de una tabla: Leidas = Migradas + SoloMapa + Excluidas.
type Conteo struct {
	Leidas    int `json:"leidas"`
	Migradas  int `json:"migradas"`
	SoloMapa  int `json:"solo_mapa"`
	Excluidas int `json:"excluidas"`
}

// Plan de carga (puro: no toca nada).
type Plan struct {
	Empresas  []EmpresaPlan      `json:"empresas"`
	Excluidos []Excluido         `json:"excluidos"`
	Avisos    []Aviso            `json:"avisos"`
	Bloqueos  []string           `json:"bloqueos"` // no vacío = no se puede cargar
	Conteos   map[string]*Conteo `json:"conteos"`
}

type planificador struct {
	p        *Plan
	cat      Catalogo
	empresas map[int64]*EmpresaPlan
	defecto  map[string]map[int64]bool // tabla → ids con borrado = 2 no migrados
}

// Planificar arma el plan desde lo leído del legado, el mapeo de unidades y
// los catálogos SUNAT de la BD destino.
func Planificar(d legado.DatosCatalogo, mapeo []UnidadMapeo, cat Catalogo) Plan {
	p := Plan{Empresas: []EmpresaPlan{}, Excluidos: []Excluido{}, Avisos: []Aviso{}, Bloqueos: []string{}, Conteos: map[string]*Conteo{}}
	pl := &planificador{p: &p, cat: cat, empresas: map[int64]*EmpresaPlan{}, defecto: map[string]map[int64]bool{}}
	for _, t := range []string{TablaCategorias, TablaMarcas, TablaPresentaciones, TablaUnidades, TablaProductos, TablaDetalles} {
		p.Conteos[t] = &Conteo{}
		pl.defecto[t] = map[int64]bool{}
	}
	var orden []int64
	for _, e := range d.Empresas {
		if !es(e.Borrado, 1) {
			pl.empresas[e.ID] = &EmpresaPlan{LegacyID: e.ID, Categorias: []MaestroPlan{}, Marcas: []MaestroPlan{},
				Presentaciones: []MaestroPlan{}, Unidades: []UnidadPlan{}, Productos: []ProductoPlan{}, DetallesAlmacen: []DetalleAlmacen{}}
			orden = append(orden, e.ID)
		}
	}
	pl.maestros(TablaCategorias, d.Categorias, true, func(e *EmpresaPlan) *[]MaestroPlan { return &e.Categorias })
	pl.maestros(TablaMarcas, d.Marcas, false, func(e *EmpresaPlan) *[]MaestroPlan { return &e.Marcas })
	pl.maestros(TablaPresentaciones, d.Presentaciones, false, func(e *EmpresaPlan) *[]MaestroPlan { return &e.Presentaciones })
	pl.unidades(d.Unidades, mapeo)
	pl.productos(d.Productos, d.Detalles)

	slices.Sort(orden)
	for _, id := range orden {
		p.Empresas = append(p.Empresas, *pl.empresas[id])
	}
	slices.SortStableFunc(p.Excluidos, func(a, b Excluido) int {
		return cmp.Or(cmp.Compare(a.Tabla, b.Tabla), cmp.Compare(a.LegacyID, b.LegacyID))
	})
	return p
}

func (pl *planificador) excluir(tabla string, id int64, motivo, detalle string) {
	pl.p.Conteos[tabla].Excluidas++
	pl.p.Excluidos = append(pl.p.Excluidos, Excluido{Tabla: tabla, LegacyID: id, Motivo: motivo, Detalle: detalle})
}

func (pl *planificador) avisar(tabla string, id int64, format string, args ...any) {
	pl.p.Avisos = append(pl.p.Avisos, Aviso{Tabla: tabla, LegacyID: id, Nota: fmt.Sprintf(format, args...)})
}

// deEmpresa: la empresa de una fila viva, o el motivo para excluirla.
func (pl *planificador) deEmpresa(borrado *int, empresa *int64) (*EmpresaPlan, string) {
	switch {
	case es(borrado, 1):
		return nil, MotivoBorrado
	case empresa == nil:
		return nil, MotivoSinEmpresa
	}
	if e := pl.empresas[*empresa]; e != nil {
		return e, ""
	}
	return nil, MotivoEmpresaNoMigrada
}

func (pl *planificador) maestros(tabla string, ms []legado.Maestro, migraDefecto bool, lista func(*EmpresaPlan) *[]MaestroPlan) {
	nombres := map[int64]unicos{}
	for _, m := range ms {
		pl.p.Conteos[tabla].Leidas++
		e, motivo := pl.deEmpresa(m.Borrado, m.EmpresaID)
		if motivo == "" && es(m.Borrado, 2) && !migraDefecto {
			motivo = MotivoPorDefecto
			pl.defecto[tabla][m.ID] = true
		}
		if motivo == "" && m.Nombre == "" {
			motivo = MotivoSinNombre
		}
		if motivo != "" {
			pl.excluir(tabla, m.ID, motivo, m.Nombre)
			continue
		}
		nombre := pl.unico(nombres, e, tabla, "nombre", m.ID, m.Nombre, maxNombreMaestro)
		pl.p.Conteos[tabla].Migradas++
		l := lista(e)
		*l = append(*l, MaestroPlan{LegacyID: m.ID, Nombre: nombre, Activo: es(m.Activo, 1)})
	}
}

// unidades aplica el mapeo revisado. Todo lo que impide confiar en él es un
// bloqueo, no una exclusión.
func (pl *planificador) unidades(us []legado.Unidad, mapeo []UnidadMapeo) {
	porID := map[int64]UnidadMapeo{}
	for _, m := range mapeo {
		porID[m.LegacyID] = m
		if !m.Revisado {
			pl.bloquear("unidad %d (%s): sin revisado = si", m.LegacyID, m.Nombre)
		}
		if m.Accion == AccionMigrar && !pl.cat.Unidades[m.CodigoSunat] {
			pl.bloquear("unidad %d (%s): %s no está activo en el catálogo SUNAT 03", m.LegacyID, m.Nombre, m.CodigoSunat)
		}
	}
	nombres, abreviaturas := map[int64]unicos{}, map[int64]unicos{}
	for _, u := range us {
		pl.p.Conteos[TablaUnidades].Leidas++
		factor, exacto := decimal(u.Cantidad)
		m, hay := porID[u.ID]
		delete(porID, u.ID)
		switch {
		case !hay:
			pl.bloquear("unidad %d (%s): no está en el mapeo", u.ID, u.Nombre)
		case m.Nombre != u.Nombre || m.Abreviatura != u.Abreviatura || m.Factor != factor:
			pl.bloquear("unidad %d: el legado cambió desde la revisión (mapeo %q/%q/%s, legado %q/%q/%s)",
				u.ID, m.Nombre, m.Abreviatura, m.Factor, u.Nombre, u.Abreviatura, factor)
		case m.Accion == AccionMigrar && es(u.Borrado, 1):
			pl.bloquear("unidad %d (%s): está borrada en el legado, no se puede migrar", u.ID, u.Nombre)
		}
		e, motivo := pl.deEmpresa(u.Borrado, u.EmpresaID)
		detalle := u.Nombre
		switch {
		case motivo != "":
		case u.Nombre == "":
			motivo = MotivoSinNombre
		case m.Accion != AccionMigrar:
			motivo, detalle = MotivoMapeo, strings.TrimSpace(u.Nombre+": "+m.Motivo)
		}
		if motivo != "" {
			pl.excluir(TablaUnidades, u.ID, motivo, detalle)
			continue
		}
		if factor == "" || factor == "0" {
			factor = ""
			pl.avisar(TablaUnidades, u.ID, "cantidad inválida: queda sin factor sugerido y sus unidades de venta no se migran")
		} else if !exacto {
			pl.avisar(TablaUnidades, u.ID, "factor redondeado a 6 decimales: %s", factor)
		}
		abreviatura := u.Abreviatura
		if abreviatura == "" {
			abreviatura = recortarRunas(u.Nombre, maxAbreviatura)
			pl.avisar(TablaUnidades, u.ID, "sin abreviatura: se usa el nombre")
		}
		pl.p.Conteos[TablaUnidades].Migradas++
		e.Unidades = append(e.Unidades, UnidadPlan{
			LegacyID:       u.ID,
			Nombre:         pl.unico(nombres, e, TablaUnidades, "nombre", u.ID, u.Nombre, maxNombreUnidad),
			Abreviatura:    pl.unico(abreviaturas, e, TablaUnidades, "abreviatura", u.ID, abreviatura, maxAbreviatura),
			CodigoSunat:    m.CodigoSunat,
			FactorSugerido: factor,
			Activo:         es(u.Activo, 1),
		})
	}
	for _, id := range claves(porID) {
		pl.avisar(TablaUnidades, id, "está en el mapeo pero no en el legado")
	}
}

func (pl *planificador) bloquear(format string, args ...any) {
	pl.p.Bloqueos = append(pl.p.Bloqueos, fmt.Sprintf(format, args...))
}

func (pl *planificador) productos(ps []legado.Producto, ds []legado.DetalleUnidad) {
	porProducto := map[int64][]legado.DetalleUnidad{}
	for _, d := range ds {
		pl.p.Conteos[TablaDetalles].Leidas++
		switch {
		case es(d.Borrado, 1):
			pl.excluir(TablaDetalles, d.ID, MotivoBorrado, detalleTexto(d))
		case d.ProductoID == nil:
			pl.excluir(TablaDetalles, d.ID, MotivoProductoNoMigrado, detalleTexto(d))
		case d.AlmacenID == nil:
			pl.excluir(TablaDetalles, d.ID, MotivoSinAlmacen, detalleTexto(d))
		default:
			porProducto[*d.ProductoID] = append(porProducto[*d.ProductoID], d)
		}
	}
	codigos, combinaciones := map[int64]unicos{}, map[int64]unicos{}
	for _, l := range ps {
		pl.p.Conteos[TablaProductos].Leidas++
		detalles := porProducto[l.ID]
		delete(porProducto, l.ID)
		e, motivo := pl.deEmpresa(l.Borrado, l.EmpresaID)
		var p ProductoPlan
		if motivo == "" {
			p, motivo = pl.producto(e, l)
		}
		var usados planDetalles
		if motivo == "" {
			usados = planificarDetalles(e, detalles)
			if len(usados.unidades) == 0 || !usados.unidades[0].EsBase {
				motivo = MotivoSinBase
			}
		}
		if motivo != "" {
			pl.excluir(TablaProductos, l.ID, motivo, l.Codigo+" "+l.Nombre)
			for _, d := range detalles {
				pl.excluir(TablaDetalles, d.ID, MotivoProductoNoMigrado, detalleTexto(d))
			}
			continue
		}
		for _, x := range usados.excluidos {
			pl.excluir(TablaDetalles, x.LegacyID, x.Motivo, x.Detalle)
		}
		p.Codigo = pl.unico(codigos, e, TablaProductos, "código", l.ID, p.Codigo, maxCodigoProducto)
		// CAT-R2: nombre + categoría + marca + presentación.
		ambito := fmt.Sprintf("\x00%d\x00%d\x00%d", p.CategoriaID, valor(p.MarcaID), valor(p.PresentacionID))
		p.Nombre = pl.unicoEn(combinaciones, e, TablaProductos, "nombre con la misma categoría, marca y presentación", l.ID,
			p.Nombre, ambito, maxNombreProducto)
		if !usados.unidades[0].Activo {
			usados.unidades[0].Activo = true
			pl.avisar(TablaDetalles, usados.unidades[0].LegacyID, "unidad base inactiva: se migra activa")
		}
		p.Unidades = usados.unidades
		pl.p.Conteos[TablaProductos].Migradas++
		pl.p.Conteos[TablaDetalles].Migradas += len(usados.unidades)
		pl.p.Conteos[TablaDetalles].SoloMapa += len(usados.almacen)
		e.Productos = append(e.Productos, p)
		e.DetallesAlmacen = append(e.DetallesAlmacen, usados.almacen...)
	}
	for _, id := range claves(porProducto) { // producto_id que no existe
		for _, d := range porProducto[id] {
			pl.excluir(TablaDetalles, d.ID, MotivoProductoNoMigrado, detalleTexto(d))
		}
	}
	for _, id := range claves(pl.empresas) {
		pl.codigosDeBarras(pl.empresas[id])
	}
}

// producto convierte la fila (sin unidades), o da el motivo para excluirla.
func (pl *planificador) producto(e *EmpresaPlan, l legado.Producto) (ProductoPlan, string) {
	p := ProductoPlan{LegacyID: l.ID, Codigo: l.Codigo, Nombre: l.Nombre, Descripcion: l.Composicion, Ubicacion: l.Ubicacion,
		ControlaLotes: es(l.ActivoLotes, 1), Activo: es(l.Activo, 1)}
	switch {
	case l.Codigo == "":
		return p, MotivoSinCodigo
	case l.Nombre == "":
		return p, MotivoSinNombre
	}
	categoria := buscarMaestro(e.Categorias, l.CategoriaID)
	if categoria == nil {
		return p, MotivoSinCategoria
	}
	p.CategoriaID = categoria.LegacyID
	if l.AfectoIGV != nil {
		p.AfectacionIGV = afectaciones[*l.AfectoIGV]
	}
	if !pl.cat.Afectaciones[p.AfectacionIGV] {
		return p, MotivoAfectacion
	}
	marca := pl.opcional(l, TablaMarcas, "marca", e.Marcas, l.MarcaID)
	presentacion := pl.opcional(l, TablaPresentaciones, "presentación", e.Presentaciones, l.PresentacionID)
	for _, m := range []*MaestroPlan{categoria, marca, presentacion} {
		if m != nil && p.Activo && !m.Activo {
			pl.avisar(TablaProductos, l.ID, "producto activo con un maestro inactivo: %s", m.Nombre)
		}
	}
	if marca != nil {
		p.MarcaID = &marca.LegacyID
	}
	if presentacion != nil {
		p.PresentacionID = &presentacion.LegacyID
	}
	if l.StockMinimo != nil {
		s, exacto := decimal(l.StockMinimo)
		p.StockMinimo = s
		if !exacto {
			pl.avisar(TablaProductos, l.ID, "stock mínimo ajustado a 6 decimales: %q", s)
		}
	}
	pl.isc(&p, l)
	return p, ""
}

// opcional: la marca o presentación migrada; nil si es la fila por defecto o,
// con aviso, si no se migró.
func (pl *planificador) opcional(l legado.Producto, tabla, nombre string, ms []MaestroPlan, id *int64) *MaestroPlan {
	if id == nil || pl.defecto[tabla][*id] {
		return nil
	}
	m := buscarMaestro(ms, id)
	if m == nil {
		pl.avisar(TablaProductos, l.ID, "%s %d no migrada: queda sin %s", nombre, *id, nombre)
	}
	return m
}

func (pl *planificador) isc(p *ProductoPlan, l legado.Producto) {
	if !es(l.AfectoISC, 1) {
		return
	}
	v, exacto := decimal(l.TasaISC)
	switch {
	case v == "" || v == "0" || (es(l.TipoTasaISC, 1) && *l.TasaISC > 100) || (!es(l.TipoTasaISC, 1) && !es(l.TipoTasaISC, 2)):
		pl.avisar(TablaProductos, l.ID, "afecto a ISC con tipo o tasa inválidos: se migra sin ISC")
		return
	case es(l.TipoTasaISC, 1):
		p.ISCSistema, p.ISCTasa = iscAlValor, v
	default:
		p.ISCSistema, p.ISCMonto = iscFijo, v
	}
	if !exacto {
		pl.avisar(TablaProductos, l.ID, "ISC redondeado a 6 decimales: %s", v)
	}
}

type planDetalles struct {
	unidades  []UnidadVentaPlan // la base primero
	almacen   []DetalleAlmacen
	excluidos []Excluido
}

// planificarDetalles arma las unidades de venta de un producto con las filas
// vivas de detalle_unidad_productos (en orden de id).
func planificarDetalles(e *EmpresaPlan, ds []legado.DetalleUnidad) planDetalles {
	var out planDetalles
	general := map[int64]int64{} // unidad → detalle del almacén 0
	motivo := func(d legado.DetalleUnidad, m string) {
		out.excluidos = append(out.excluidos, Excluido{LegacyID: d.ID, Motivo: m, Detalle: detalleTexto(d)})
	}
	unidad := func(d legado.DetalleUnidad) *UnidadPlan {
		if d.UnidadID == nil {
			return nil
		}
		for i := range e.Unidades {
			if e.Unidades[i].LegacyID == *d.UnidadID {
				return &e.Unidades[i]
			}
		}
		return nil
	}
	hayBase := false
	for _, d := range ds {
		if *d.AlmacenID != 0 {
			continue
		}
		u := unidad(d)
		switch {
		case u == nil:
			motivo(d, MotivoUnidadNoMigrada)
			continue
		case u.FactorSugerido == "":
			motivo(d, MotivoSinFactor)
			continue
		case general[u.LegacyID] != 0:
			motivo(d, MotivoRepetida)
			continue
		}
		general[u.LegacyID] = d.ID
		v := UnidadVentaPlan{LegacyID: d.ID, UnidadID: u.LegacyID, Factor: u.FactorSugerido,
			EsBase: u.FactorSugerido == "1" && !hayBase, CodigoBarras: d.Codigo, Activo: es(d.Activo, 1)}
		if v.EsBase {
			hayBase = true
			out.unidades = slices.Insert(out.unidades, 0, v)
		} else {
			out.unidades = append(out.unidades, v)
		}
	}
	for _, d := range ds {
		if *d.AlmacenID == 0 {
			continue
		}
		u := unidad(d)
		switch {
		case u == nil:
			motivo(d, MotivoUnidadNoMigrada)
		case general[u.LegacyID] == 0:
			motivo(d, MotivoSinUnidadGeneral)
		default:
			out.almacen = append(out.almacen, DetalleAlmacen{LegacyID: d.ID, AlmacenID: *d.AlmacenID,
				GeneralID: general[u.LegacyID], CodigoUnidad: d.Codigo})
		}
	}
	return out
}

// codigosDeBarras quita los repetidos en el tenant y los iguales al código de
// OTRO producto (CAT-R1, R340).
func (pl *planificador) codigosDeBarras(e *EmpresaPlan) {
	dueno := map[string]int64{} // código de producto → producto
	for _, p := range e.Productos {
		dueno[strings.ToLower(p.Codigo)] = p.LegacyID
	}
	barras := map[string]bool{}
	for i := range e.Productos {
		p := &e.Productos[i]
		for j := range p.Unidades {
			u := &p.Unidades[j]
			if u.CodigoBarras == "" {
				continue
			}
			k := strings.ToLower(u.CodigoBarras)
			if otro, hay := dueno[k]; barras[k] || (hay && otro != p.LegacyID) {
				pl.avisar(TablaDetalles, u.LegacyID, "código de barras %q ya usado por otro producto o unidad: se migra sin él", u.CodigoBarras)
				u.CodigoBarras = ""
				continue
			}
			barras[k] = true
		}
	}
}

// unicos: valores usados en un tenant (en minúsculas, como los índices v2).
type unicos map[string]bool

func (pl *planificador) unico(por map[int64]unicos, e *EmpresaPlan, tabla, campo string, id int64, v string, maximo int) string {
	return pl.unicoEn(por, e, tabla, campo, id, v, "", maximo)
}

// unicoEn devuelve v, o v-<id legado> si ya se usa en el tenant y el ámbito.
func (pl *planificador) unicoEn(por map[int64]unicos, e *EmpresaPlan, tabla, campo string, id int64, v, ambito string, maximo int) string {
	if por[e.LegacyID] == nil {
		por[e.LegacyID] = unicos{}
	}
	usados, original, sufijo := por[e.LegacyID], v, ""
	for usados[strings.ToLower(v)+ambito] {
		sufijo += "-" + strconv.FormatInt(id, 10)
		v = recortarRunas(original, maximo-len(sufijo)) + sufijo
	}
	usados[strings.ToLower(v)+ambito] = true
	if v != original {
		pl.avisar(tabla, id, "%s repetido en la empresa: %q → %q", campo, original, v)
	}
	return v
}

func buscarMaestro(ms []MaestroPlan, id *int64) *MaestroPlan {
	if id == nil {
		return nil
	}
	for i := range ms {
		if ms[i].LegacyID == *id {
			return &ms[i]
		}
	}
	return nil
}

func detalleTexto(d legado.DetalleUnidad) string {
	return fmt.Sprintf("producto %d, unidad %d, almacén %d, código %q", valor(d.ProductoID), valor(d.UnidadID), valor(d.AlmacenID), d.Codigo)
}

// decimal: double del legado → numeric(18,6) en su forma canónica ("0.5").
// "" si es NULL, negativo o no cabe; exacto = false si se perdió algo.
func decimal(f *float64) (string, bool) {
	if f == nil {
		return "", true
	}
	if math.IsNaN(*f) || *f < 0 || *f >= 1e12 {
		return "", false
	}
	s := strconv.FormatFloat(*f, 'f', 6, 64)
	s = strings.TrimSuffix(strings.TrimRight(s, "0"), ".")
	v, err := strconv.ParseFloat(s, 64)
	return s, err == nil && v == *f
}

func es(v *int, n int) bool { return v != nil && *v == n }

func valor(v *int64) int64 {
	if v == nil {
		return 0
	}
	return *v
}

func recortarRunas(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	return strings.TrimSpace(string([]rune(s)[:n]))
}

// claves ordenadas (informes deterministas).
func claves[V any](m map[int64]V) []int64 {
	out := make([]int64, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}
