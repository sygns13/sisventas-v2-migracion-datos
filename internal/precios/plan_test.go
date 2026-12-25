package precios

import (
	"bytes"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sygns13/sisventas-v2-migracion-datos/internal/catalogo"
	"github.com/sygns13/sisventas-v2-migracion-datos/internal/legado"
)

var hoy = time.Date(2026, 1, 15, 10, 0, 0, 0, time.UTC)

func unidad(id int64, nombre string, factor float64) legado.Unidad {
	return legado.Unidad{Maestro: legado.Maestro{ID: id, Nombre: nombre, EmpresaID: new(int64(1)), Activo: new(1), Borrado: new(0)}, Cantidad: new(factor)}
}

func almacen(id int64, nombre string, activo, borrado int) legado.Almacen {
	return legado.Almacen{ID: id, Nombre: nombre, EmpresaID: new(int64(1)), Activo: new(activo), Borrado: new(borrado)}
}

// base: producto 8 (Unidad y Caja X6, con precio en el almacén 1) y 9 (solo
// Unidad), como el legado real; 12 filas de precio en total no hacen falta.
func base() (legado.DatosPrecios, catalogo.Plan) {
	d := legado.DatosPrecios{
		Catalogo: legado.DatosCatalogo{
			Unidades: []legado.Unidad{unidad(1, "Unidad", 1), unidad(4, "Caja X6", 6)},
			Detalles: make([]legado.DetalleUnidad, 5),
		},
		Almacenes:      []legado.Almacen{almacen(1, "Sede", 0, 0), almacen(2, "Sede", 1, 0), almacen(3, "Vieja", 1, 1)},
		PrimeraVenta:   map[int64]time.Time{1: time.Date(2023, 9, 8, 13, 0, 0, 0, time.UTC)},
		PrecioProducto: map[int64]*float64{8: new(7.6), 9: new(3.6)},
		PrecioDetalle:  map[int64]*float64{80: new(7.6), 81: new(45.0), 82: new(5.5), 90: new(3.6)},
	}
	cat := catalogo.Plan{
		Empresas: []catalogo.EmpresaPlan{{LegacyID: 1,
			Productos: []catalogo.ProductoPlan{
				{LegacyID: 8, Nombre: "ABC", Activo: true, Unidades: []catalogo.UnidadVentaPlan{
					{LegacyID: 80, UnidadID: 1, Factor: "1", EsBase: true, Activo: true}, {LegacyID: 81, UnidadID: 4, Factor: "6", Activo: true}}},
				{LegacyID: 9, Nombre: "Leche", Activo: true, Unidades: []catalogo.UnidadVentaPlan{{LegacyID: 90, UnidadID: 1, Factor: "1", EsBase: true, Activo: true}}},
			},
			DetallesAlmacen: []catalogo.DetalleAlmacen{{LegacyID: 82, AlmacenID: 1, GeneralID: 80}},
		}},
		Excluidos: []catalogo.Excluido{{Tabla: catalogo.TablaDetalles, LegacyID: 70, Motivo: catalogo.MotivoBorrado},
			{Tabla: catalogo.TablaProductos, LegacyID: 7, Motivo: catalogo.MotivoBorrado}},
	}
	return d, cat
}

func comprobarConteo(t *testing.T, p Plan) {
	t.Helper()
	if c := p.Conteo; c.Leidas != c.Migradas+c.Excluidas || len(p.Excluidos) != c.Excluidas {
		t.Errorf("no cuadra: %+v, %d excluidos", c, len(p.Excluidos))
	}
}

func avisos(p Plan) string {
	var b strings.Builder
	for _, a := range p.Avisos {
		b.WriteString(a.Nota + "\n")
	}
	return b.String()
}

func TestPlanificar_Listas(t *testing.T) {
	d, cat := base()
	p := Planificar(d, cat, hoy)
	comprobarConteo(t, p)
	e := p.Empresas[0]
	if len(e.Listas) != 2 || p.Conteo.Migradas != 4 || !slices.Equal(e.BasesActivas, []int64{80, 90}) {
		t.Fatalf("plan = %+v", e)
	}
	g, a := e.Listas[0], e.Listas[1]
	if g.Ref != RefGeneral || !g.Predeterminada || !g.DerivarPorFactor || g.AlmacenID != nil || g.VigenteDesde != "2023-09-08" || len(g.Items) != 3 ||
		g.Items[1] != (ItemPlan{DetalleID: 81, UnidadID: 81, ProductoID: 8, Valor: "45", Activo: true}) {
		t.Errorf("General = %+v", g)
	}
	if a.Ref != "almacen:1" || a.Nombre != "Establecimiento Sede" || a.Predeterminada || a.DerivarPorFactor || *a.AlmacenID != 1 ||
		!slices.Equal(a.Items, []ItemPlan{{DetalleID: 82, UnidadID: 80, ProductoID: 8, Valor: "5.5", Activo: true}}) {
		t.Errorf("almacén = %+v", a)
	}
	if !strings.Contains(avisos(p), "inactivo") {
		t.Errorf("falta el aviso del almacén inactivo: %s", avisos(p))
	}
	var out bytes.Buffer
	if err := EscribirPlan(&out, p); err != nil || !strings.Contains(out.String(), `LISTA "General" desde 2023-09-08`) {
		t.Errorf("%v %s", err, out.String())
	}
}

func TestPlanificar_Precios(t *testing.T) {
	d, cat := base()
	d.PrecioDetalle[80] = nil             // base sin precio: el del producto
	d.PrecioDetalle[81] = nil             // presentación sin precio: se deriva
	d.PrecioDetalle[90] = new(4.0)        // distinto de productos.precio_unidad: gana la fila
	d.PrecioDetalle[82] = new(1.23456789) // más de 6 decimales
	d.Catalogo.Detalles = make([]legado.DetalleUnidad, 9)
	for id, v := range map[int64]*float64{83: nil, 84: new(-1.0), 85: new(0.0), 86: new(2.0)} {
		d.PrecioDetalle[id] = v
		al := int64(2)
		if id == 86 {
			al = 3
		}
		cat.Empresas[0].DetallesAlmacen = append(cat.Empresas[0].DetallesAlmacen, catalogo.DetalleAlmacen{LegacyID: id, AlmacenID: al, GeneralID: 80})
	}
	p := Planificar(d, cat, hoy)
	comprobarConteo(t, p)
	l := p.Empresas[0].Listas
	if len(l) != 3 || len(l[0].Items) != 2 || l[0].Items[0].Valor != "7.6" || l[0].Items[1].Valor != "4" || l[1].Items[0].Valor != "1.234568" ||
		len(l[2].Items) != 1 || l[2].Items[0].Valor != "0" || l[2].Nombre != "Establecimiento Sede-2" {
		t.Errorf("listas = %+v", l)
	}
	motivos := map[int64]string{}
	for _, x := range p.Excluidos {
		motivos[x.LegacyID] = x.Motivo
	}
	for id, m := range map[int64]string{70: catalogo.MotivoBorrado, 81: MotivoSinPrecio, 83: MotivoSinPrecioAlmacen, 84: MotivoPrecioInvalido, 86: MotivoAlmacen} {
		if motivos[id] != m {
			t.Errorf("%d: %q, quiero %q", id, motivos[id], m)
		}
	}
	for _, a := range []string{"se usa productos.precio_unidad", "distinto de productos.precio_unidad", "precio 0", "redondeado", "nombre repetido"} {
		if !strings.Contains(avisos(p), a) {
			t.Errorf("falta el aviso %q en:\n%s", a, avisos(p))
		}
	}

	d.PrecioProducto[8] = nil // ni la fila ni el producto
	if p = Planificar(d, cat, hoy); slices.ContainsFunc(p.Empresas[0].Listas[0].Items, func(i ItemPlan) bool { return i.UnidadID == 80 }) {
		t.Error("sin ningún precio no hay ítem")
	}
	comprobarConteo(t, p)
}

func TestPlanificar_Vigencia(t *testing.T) {
	d, cat := base()
	d.PrimeraVenta = nil
	p := Planificar(d, cat, hoy)
	if e := p.Empresas[0]; e.Listas[0].VigenteDesde != "2026-01-15" || e.OrigenFecha != legado.OrigenCorrida || !strings.Contains(avisos(p), "fecha de la corrida") {
		t.Errorf("sin ventas ni creación: %+v", e)
	}
	d.Empresas = []legado.EmpresaOrg{{ID: 1, CreadoEn: new(time.Date(2022, 3, 4, 5, 6, 7, 0, time.UTC))}}
	if e := Planificar(d, cat, hoy).Empresas[0]; e.Listas[1].VigenteDesde != "2022-03-04" {
		t.Errorf("con creación: %+v", e)
	}
}

// R262: 7.6 × 6 da 45.59 en double (TRUNCATE de MySQL) y 45.60 en decimal.
func TestPlanificar_Derivados(t *testing.T) {
	d, cat := base()
	if e := Planificar(d, cat, hoy).Empresas[0]; e.Derivables != 1 || len(e.Derivados) != 0 { // solo Leche × Caja; ABC × Caja tiene precio propio
		t.Errorf("con precio propio: %d %+v", e.Derivables, e.Derivados)
	}
	d.PrecioDetalle[81] = nil
	e := Planificar(d, cat, hoy).Empresas[0]
	if e.Derivables != 2 || len(e.Derivados) != 1 || e.Derivados[0] != (Derivado{ProductoID: 8, Producto: "ABC", Unidad: "Caja X6", Factor: "6",
		PrecioBase: "7.6", Legado: "45.59", V2: "45.60", EnV2: true}) {
		t.Errorf("sin precio propio: %d %+v", e.Derivables, e.Derivados)
	}
	for _, c := range []struct{ precio, factor, quiere string }{{"3.333", "3", "9.99"}, {"0.005", "1", "0.00"}, {"1.1", "1.1", "1.21"}} {
		if v := truncar(c.precio, c.factor); v != c.quiere {
			t.Errorf("truncar(%s × %s) = %s, quiero %s", c.precio, c.factor, v, c.quiere)
		}
	}
}

func venta(id, almacen int64, lineas ...legado.LineaVenta) legado.Venta {
	return legado.Venta{ID: id, EmpresaID: 1, AlmacenID: almacen, Fecha: time.Date(2025, 1, 2, 3, 0, 0, 0, time.UTC),
		Afecto: 10, IGV: 1.8, Total: 12.3, ICBPER: 0.5, Lineas: lineas}
}

func linea(id, producto int64, unidad string, factor, precio float64) legado.LineaVenta {
	return legado.LineaVenta{ID: id, ProductoID: producto, Unidad: unidad, Factor: factor, Cantidad: 2, Precio: precio, Total: 2 * precio}
}

func TestPlanificar_Muestra(t *testing.T) {
	d, cat := base()
	conDescuento := linea(3, 8, "Caja X6", 6, 45)
	conDescuento.Descuento, conDescuento.TipoDescuento = 5, legado.DescuentoPorcentaje
	fijo := linea(4, 9, "Unidad", 1, 3.6)
	fijo.Descuento, fijo.TipoDescuento = 0.5, legado.DescuentoFijo
	d.Ventas = []legado.Venta{
		venta(1, 1, linea(1, 8, "Unidad", 1, 5.5)),
		venta(2, 2, linea(2, 8, "Unidad", 1, 7), conDescuento, fijo),
		venta(3, 1, linea(5, 8, "Unidad", 1, 5.5), linea(6, 99, "Unidad", 1, 1)), // producto no migrado
		venta(4, 3, linea(7, 8, "Unidad", 1, 5.5)),                               // almacén borrado
		venta(5, 1),
		venta(6, 1, linea(8, 8, "Caja X6", 12, 5.5)), // la unidad ya no tiene ese factor
	}
	p := Planificar(d, cat, hoy)
	m := p.Empresas[0].Muestra
	if len(m) != 2 || m[0].LegacyID != 2 || m[1].LegacyID != 1 {
		t.Fatalf("muestra = %+v", m)
	}
	if n := strings.Count(avisos(p), "fuera de la muestra"); n != 4 {
		t.Errorf("%d ventas avisadas fuera de la muestra, quiero 4:\n%s", n, avisos(p))
	}
	if m[0].Total != "11.80" || m[0].Base != "10.00" || m[0].IGV != "1.80" || m[0].Fecha != "2025-01-02" {
		t.Errorf("totales sin ICBPER = %+v", m[0])
	}
	if l := m[0].Lineas; l[0].PrecioLista != "7.6" || l[0].PrecioVenta != "7" || l[1].Porcentaje != "5" || l[1].Monto != "" || l[2].Monto != "0.5" {
		t.Errorf("líneas = %+v", l)
	}
	if m[1].Lineas[0].PrecioLista != "5.5" {
		t.Errorf("en el almacén 1 rige su precio: %+v", m[1].Lineas[0])
	}
	for id := range int64(TamanoMuestra + 5) {
		d.Ventas = append(d.Ventas, venta(10+id, 1, linea(100+id, 8, "Unidad", 1, 5.5)))
	}
	if m = Planificar(d, cat, hoy).Empresas[0].Muestra; len(m) != TamanoMuestra || m[0].LegacyID != 24 {
		t.Errorf("%d ventas desde la %d", len(m), m[0].LegacyID)
	}
}
