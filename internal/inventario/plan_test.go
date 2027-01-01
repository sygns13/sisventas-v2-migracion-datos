package inventario

import (
	"bytes"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sygns13/sisventas-v2-migracion-datos/internal/catalogo"
	"github.com/sygns13/sisventas-v2-migracion-datos/internal/legado"
)

func almacen(id int64, borrado int) legado.Almacen {
	return legado.Almacen{ID: id, Nombre: "A", EmpresaID: new(int64(1)), Activo: new(1), Borrado: new(borrado)}
}

func stock(id, producto, alm int64, cantidad float64) legado.Stock {
	return legado.Stock{ID: id, ProductoID: new(producto), AlmacenID: new(alm), Cantidad: new(cantidad), Borrado: new(0)}
}

func loteDe(id, producto int64, nombre string, orden int, cantidad float64, activo int) legado.Lote {
	return legado.Lote{ID: id, ProductoID: new(producto), AlmacenID: new(int64(1)), Orden: new(orden), Nombre: nombre,
		FechaIngreso: new(time.Date(2022, 3, 1, 0, 0, 0, 0, time.UTC)), Cantidad: new(cantidad), Activo: new(activo), Borrado: new(0)}
}

func retiro(id, producto int64, tipo int, cantidad float64, creado time.Time) legado.Retiro {
	return legado.Retiro{ID: id, ProductoID: new(producto), AlmacenID: new(int64(1)), LoteID: new(int64(0)), Tipo: new(tipo), Cantidad: new(cantidad),
		UserID: new(int64(2)), Motivo: "ajuste", Fecha: new(creado.In(lima).Truncate(24 * time.Hour)), Hora: creado.In(lima).Format(time.TimeOnly),
		CreadoEn: new(creado), Borrado: new(0)}
}

var (
	t0 = time.Date(2022, 5, 10, 15, 0, 0, 0, time.UTC)
	t3 = t0.Add(30 * time.Minute) // el del retiro 3
)

// base: producto 8 (con lotes, gravado, Unidad y Caja) y 9 (sin lotes,
// exonerado) en el almacén 1; el almacén 3 está borrado.
func base() (legado.DatosInventario, catalogo.Plan) {
	d := legado.DatosInventario{
		Catalogo:      legado.DatosCatalogo{Detalles: make([]legado.DetalleUnidad, 4)},
		Almacenes:     []legado.Almacen{almacen(1, 0), almacen(2, 0), almacen(3, 1)},
		Configs:       []legado.Config{{Clave: "igv_peru", Valor: "18"}},
		Stocks:        []legado.Stock{stock(1, 8, 1, 100), stock(2, 9, 1, 10)},
		Lotes:         []legado.Lote{loteDe(11, 8, "L1", 1, 60, 1), loteDe(12, 8, "L2", 2, 40, 1)},
		Retiros:       []legado.Retiro{retiro(1, 8, 1, 30, t0), retiro(2, 8, 0, 5, t0.Add(time.Hour)), retiro(3, 9, 1, 21, t3)},
		CostoProducto: map[int64]*float64{8: new(5.4), 9: new(3.5)},
		CostoDetalle:  map[int64]*float64{80: new(5.4), 81: new(32.0), 82: new(3.4), 90: new(3.5)},
	}
	cat := catalogo.Plan{Empresas: []catalogo.EmpresaPlan{{LegacyID: 1,
		Productos: []catalogo.ProductoPlan{
			{LegacyID: 8, Nombre: "ABC", AfectacionIGV: "10", ControlaLotes: true, Activo: true, Unidades: []catalogo.UnidadVentaPlan{
				{LegacyID: 80, UnidadID: 1, Factor: "1", EsBase: true, Activo: true}, {LegacyID: 81, UnidadID: 4, Factor: "6", Activo: true}}},
			{LegacyID: 9, Nombre: "Leche", AfectacionIGV: "20", Activo: true, Unidades: []catalogo.UnidadVentaPlan{{LegacyID: 90, UnidadID: 1, Factor: "1", EsBase: true, Activo: true}}},
		},
		DetallesAlmacen: []catalogo.DetalleAlmacen{{LegacyID: 82, AlmacenID: 1, GeneralID: 80}},
	}}}
	return d, cat
}

// planificar y comprobar lo que vale para todo plan: los conteos cuadran, cada
// kardex suma su físico y termina en él, y los lotes suman el físico.
func planificar(t *testing.T, d legado.DatosInventario, cat catalogo.Plan) Plan {
	t.Helper()
	p := Planificar(d, cat)
	excluidas := 0
	for tb, c := range p.Conteos {
		excluidas += c.Excluidas
		if c.Leidas != c.Migradas+c.Excluidas {
			t.Errorf("%s no cuadra: %+v", tb, *c)
		}
	}
	if excluidas != len(p.Excluidos) {
		t.Errorf("%d excluidas, %d listadas", excluidas, len(p.Excluidos))
	}
	for _, e := range p.Empresas {
		if len(e.Bloqueos) > 0 {
			continue
		}
		for _, x := range e.Existencias {
			kardex, saldo, lotes := rat("0"), "0", rat("0")
			for _, doc := range e.Documentos {
				for _, m := range doc.Movimientos {
					if doc.AlmacenID == x.AlmacenID && m.ProductoID == x.ProductoID {
						kardex.Add(kardex, rat(m.Cantidad))
						saldo = m.Saldo
						if texto(kardex) != m.Saldo {
							t.Errorf("movimiento %+v: saldo %s", m, texto(kardex))
						}
					}
				}
			}
			for _, l := range e.Lotes {
				if l.Activo && l.AlmacenID == x.AlmacenID && l.ProductoID == x.ProductoID {
					lotes.Add(lotes, rat(l.Fisico))
				}
			}
			if saldo != x.Fisico || (x.ControlaLotes && texto(lotes) != x.Fisico) {
				t.Errorf("existencia %+v: kardex %s, lotes %s", x, saldo, texto(lotes))
			}
		}
	}
	return p
}

func avisos(p Plan) string {
	var b strings.Builder
	for _, a := range p.Avisos {
		b.WriteString(a.Nota + "\n")
	}
	return b.String()
}

func motivo(p Plan, tabla string, id int64) string {
	for _, x := range p.Excluidos {
		if x.Tabla == tabla && x.LegacyID == id {
			return x.Motivo
		}
	}
	return ""
}

func TestPlanificar_Base(t *testing.T) {
	d, cat := base()
	p := planificar(t, d, cat)
	e := p.Empresas[0]
	if len(e.Bloqueos) != 0 || len(p.Excluidos) != 0 || e.TasaIGV != "18.00" {
		t.Fatalf("%+v", p)
	}
	if !slices.Equal(e.Existencias, []ExistenciaPlan{
		{ProductoID: 8, AlmacenID: 1, ControlaLotes: true, StockLegado: "100", Fisico: "100", CostoPromedio: "2.881356"}, // 3.4 / 1.18, propio del almacén
		{ProductoID: 9, AlmacenID: 1, StockLegado: "10", Fisico: "10", CostoPromedio: "3.5"}}) {                          // exonerado: sin cambio
		t.Errorf("existencias = %+v", e.Existencias)
	}
	if !slices.Equal(e.Costos, []CostoPlan{{80, 8, "5.4", "4.576271"}, {81, 8, "32", "27.118644"}, {90, 9, "3.5", "3.5"}}) {
		t.Errorf("costos = %+v", e.Costos)
	}
	// 3 históricos y un INICIAL del almacén: +75 (100 − 25) y −11 (10 − 21).
	if len(e.Documentos) != 4 {
		t.Fatalf("documentos = %+v", e.Documentos)
	}
	i := e.Documentos[3]
	if i.Tipo != docInicial || i.RegistradoEn != nil || i.UsuarioID != 0 || !slices.Equal(i.Movimientos, []MovimientoPlan{
		{ProductoID: 8, Cantidad: "75", Saldo: "100", Costo: "2.881356"}, {ProductoID: 9, Cantidad: "-11", Saldo: "10", Costo: "3.5"}}) {
		t.Errorf("inicial = %+v", i)
	}
	if h := e.Documentos[2]; h.Tipo != docRetiro || h.UsuarioID != 2 || h.Movimientos[0].Cantidad != "-5" || h.Movimientos[0].Costo != "" {
		t.Errorf("retiro = %+v", h)
	}
	var out bytes.Buffer
	if err := EscribirPlan(&out, p); err != nil || !strings.Contains(out.String(), "INICIAL") {
		t.Errorf("%v %s", err, out.String())
	}
}

func TestPlanificar_SinDiferenciaNoHayInicial(t *testing.T) {
	d, cat := base()
	d.Retiros = []legado.Retiro{retiro(1, 8, 1, 100, t0), retiro(3, 9, 1, 10, t3)}
	if e := planificar(t, d, cat).Empresas[0]; len(e.Documentos) != 2 {
		t.Errorf("documentos = %+v", e.Documentos)
	}
}

func TestPlanificar_Stocks(t *testing.T) {
	d, cat := base()
	borrado := stock(7, 8, 1, 1)
	borrado.Borrado = new(1)
	d.Stocks = append(d.Stocks, stock(3, 9, 1, 2.5), stock(4, 8, 2, -3), stock(5, 8, 3, 30), stock(6, 77, 1, 1), borrado,
		legado.Stock{ID: 8, ProductoID: new(int64(9))}, legado.Stock{ID: 9})
	p := planificar(t, d, cat)
	e := p.Empresas[0]
	if len(e.Existencias) != 3 || e.Existencias[1].StockLegado != "-3" || e.Existencias[1].Fisico != "0" || e.Existencias[2].Fisico != "12.5" {
		t.Errorf("existencias = %+v", e.Existencias)
	}
	for id, m := range map[int64]string{5: MotivoAlmacen, 6: MotivoProducto, 7: MotivoBorrado, 8: MotivoAlmacen, 9: MotivoProducto} {
		if g := motivo(p, TablaStocks, id); g != m {
			t.Errorf("stock %d: %q, se esperaba %q", id, g, m)
		}
	}
	if a := avisos(p); !strings.Contains(a, "2 filas de stock") || !strings.Contains(a, "se migra en 0") {
		t.Errorf("avisos: %s", a)
	}
}

func TestPlanificar_Lotes(t *testing.T) {
	d, cat := base()
	borrado := loteDe(20, 8, "L9", 9, 5, 1)
	borrado.Borrado = new(1)
	largo := strings.Repeat("x", 80)
	d.Stocks[0].Cantidad = new(103.0)
	d.Lotes = append(d.Lotes, loteDe(13, 8, "l1", 3, 1, 1), loteDe(14, 8, "L2", 4, 50, 2), loteDe(15, 8, "", 5, 1, 1), loteDe(16, 8, largo, 6, 1, 1),
		loteDe(17, 9, "N", 1, 1, 1), borrado)
	p := planificar(t, d, cat)
	e := p.Empresas[0]
	codigos := []string{}
	for _, l := range e.Lotes {
		codigos = append(codigos, l.Codigo)
	}
	if !slices.Equal(codigos, []string{"L1", "L2", "l1 (13)", "L2 (14)", "LOTE (15)", largo[:60]}) {
		t.Errorf("códigos = %q", codigos)
	}
	if l := e.Lotes[3]; l.Activo || l.Fisico != "0" || l.SinRecibir != "50" {
		t.Errorf("sin recibir = %+v", l)
	}
	if motivo(p, TablaLotes, 17) != MotivoSinLotes || motivo(p, TablaLotes, 20) != MotivoBorrado {
		t.Errorf("excluidos = %+v", p.Excluidos)
	}
}

// Los códigos de lote largos y repetidos conservan el sufijo dentro del límite.
func TestPlanificar_LotesLargosRepetidos(t *testing.T) {
	d, cat := base()
	largo := strings.Repeat("ñ", 80)
	d.Lotes = []legado.Lote{loteDe(11, 8, largo, 1, 60, 1), loteDe(12, 8, largo, 2, 40, 1)}
	e := planificar(t, d, cat).Empresas[0]
	if c := e.Lotes[1].Codigo; len([]rune(c)) != 60 || !strings.HasSuffix(c, " (12)") {
		t.Errorf("código = %q", c)
	}
}

// P-INV-07: si faltan lotes, AJUSTE-MIGRACION; si sobran, la empresa no se carga.
func TestPlanificar_LotesYStock(t *testing.T) {
	d, cat := base()
	d.Stocks[0].Cantidad = new(100.5)
	e := planificar(t, d, cat).Empresas[0]
	if a := e.Lotes[2]; a.Codigo != CodigoAjuste || a.LegacyID != 0 || a.Fisico != "0.5" || a.Orden != 3 || !a.Activo {
		t.Errorf("ajuste = %+v", a)
	}
	d.Stocks[0].Cantidad = new(99.0)
	if b := Planificar(d, cat).Empresas[0].Bloqueos; len(b) != 1 || !strings.Contains(b[0], "P-INV-07") {
		t.Errorf("bloqueos = %v", b)
	}
}

func TestPlanificar_Bloqueos(t *testing.T) {
	for nombre, c := range map[string]struct {
		cambio func(*legado.DatosInventario)
		quiere string
	}{
		"stock fuera de rango": {func(d *legado.DatosInventario) { d.Stocks[1].Cantidad = new(1e15) }, "stock 2"},
		"lote negativo":        {func(d *legado.DatosInventario) { d.Lotes[0].Cantidad = new(-1.0) }, "lote 11"},
		"lote sin ingreso":     {func(d *legado.DatosInventario) { d.Lotes[0].FechaIngreso = nil }, "sin fecha de ingreso"},
		"kardex negativo":      {func(d *legado.DatosInventario) { d.Retiros[0].Tipo = new(0) }, "queda negativo"},
	} {
		d, cat := base()
		c.cambio(&d)
		if b := strings.Join(Planificar(d, cat).Empresas[0].Bloqueos, "; "); !strings.Contains(b, c.quiere) {
			t.Errorf("%s: %q", nombre, b)
		}
	}
	d, cat := base()
	cat.Bloqueos = []string{"unidad 4: sin revisado = si"}
	if p := Planificar(d, cat); len(p.Bloqueos) != 1 {
		t.Errorf("bloqueos = %v", p.Bloqueos)
	}
}

func TestPlanificar_Kardex(t *testing.T) {
	d, cat := base()
	// 02:00 en Lima: el legado marcó el día anterior.
	madrugada := retiro(4, 8, 1, 1, time.Date(2022, 6, 2, 7, 0, 0, 0, time.UTC))
	madrugada.Fecha = new(time.Date(2022, 6, 1, 0, 0, 0, 0, time.UTC))
	madrugada.LoteID = new(int64(11))
	sinCreado := retiro(5, 8, 1, 2, time.Date(2022, 7, 1, 3, 0, 0, 0, time.UTC))
	sinCreado.CreadoEn, sinCreado.Fecha, sinCreado.Hora = nil, new(time.Date(2022, 6, 30, 0, 0, 0, 0, time.UTC)), "22:00:00"
	loteBorrado := retiro(6, 8, 1, 3, t0.Add(48*time.Hour))
	loteBorrado.LoteID, loteBorrado.Motivo = new(int64(99)), ""
	mismo := retiro(7, 9, 1, 1, t3) // la misma existencia e instante que el 3
	repetido := retiro(8, 9, 1, 1, t3)
	sinFecha := retiro(12, 8, 1, 1, t0)
	sinFecha.CreadoEn, sinFecha.Hora = nil, "x"
	d.Retiros = append(d.Retiros, madrugada, sinCreado, loteBorrado, mismo, repetido, retiro(9, 8, 1, 0, t0), retiro(10, 8, 2, 1, t0),
		retiro(11, 77, 1, 1, t0), sinFecha)
	p := planificar(t, d, cat)
	docs := map[int64]DocumentoPlan{}
	movs := map[int64]MovimientoPlan{}
	for _, x := range p.Empresas[0].Documentos {
		for _, m := range x.Movimientos {
			docs[m.LegacyID], movs[m.LegacyID] = x, m
		}
	}
	if f := fechaLima(*docs[4].RegistradoEn); f != "2022-06-02" || movs[4].LoteID != 11 {
		t.Errorf("madrugada: %s %+v", f, movs[4])
	}
	if x := docs[5].RegistradoEn; !x.Equal(time.Date(2022, 7, 1, 3, 0, 0, 0, time.UTC)) || fechaLima(*x) != "2022-06-30" {
		t.Errorf("sin created_at: %v", x)
	}
	if movs[6].LoteID != 0 || docs[6].Motivo != sinMotivo {
		t.Errorf("lote borrado: %+v %+v", movs[6], docs[6])
	}
	// La misma existencia en el mismo instante: el orden del kardex exige instantes distintos.
	if !docs[7].RegistradoEn.After(*docs[3].RegistradoEn) || !docs[8].RegistradoEn.After(*docs[7].RegistradoEn) {
		t.Errorf("instantes: %v %v %v", docs[3].RegistradoEn, docs[7].RegistradoEn, docs[8].RegistradoEn)
	}
	for id, m := range map[int64]string{9: MotivoCantidad, 10: MotivoTipo, 11: MotivoProducto, 12: MotivoSinFecha} {
		if g := motivo(p, TablaRetiros, id); g != m {
			t.Errorf("retiro %d: %q, se esperaba %q", id, g, m)
		}
	}
	if a := avisos(p); !strings.Contains(a, "1 movimientos de lotes no migrados quedan sin lote (6)") || !strings.Contains(a, "rige created_at") {
		t.Errorf("avisos: %s", a)
	}
}

// Productos distintos en el mismo instante, usuario y motivo: un solo documento.
func TestPlanificar_AgrupaDocumentos(t *testing.T) {
	d, cat := base()
	d.Retiros = []legado.Retiro{retiro(1, 8, 1, 30, t0), retiro(2, 9, 1, 1, t0), retiro(3, 9, 0, 1, t0.Add(time.Minute))}
	if e := planificar(t, d, cat).Empresas[0]; len(e.Documentos) != 3 || len(e.Documentos[0].Movimientos) != 2 {
		t.Errorf("documentos = %+v", e.Documentos)
	}
}

func TestPlanificar_Costos(t *testing.T) {
	d, cat := base()
	d.Catalogo.Detalles = make([]legado.DetalleUnidad, 7)
	cat.Empresas[0].DetallesAlmacen = append(cat.Empresas[0].DetallesAlmacen, catalogo.DetalleAlmacen{LegacyID: 83, AlmacenID: 1, GeneralID: 81},
		catalogo.DetalleAlmacen{LegacyID: 84, AlmacenID: 2, GeneralID: 80})
	cat.Excluidos = []catalogo.Excluido{{Tabla: catalogo.TablaDetalles, LegacyID: 70, Motivo: catalogo.MotivoBorrado},
		{Tabla: catalogo.TablaProductos, LegacyID: 7, Motivo: catalogo.MotivoBorrado}}
	d.CostoDetalle[80], d.CostoDetalle[81], d.CostoDetalle[82], d.CostoDetalle[90] = nil, new(-1.0), nil, new(3.6)
	p := planificar(t, d, cat)
	e := p.Empresas[0]
	if len(e.Costos) != 2 || e.Costos[0].Costo != "4.576271" || e.Costos[1].Costo != "3.6" || e.Existencias[0].CostoPromedio != "4.576271" {
		t.Errorf("costos = %+v, existencias %+v", e.Costos, e.Existencias)
	}
	for id, m := range map[int64]string{70: MotivoBorrado, 81: MotivoCostoInvalido, 82: MotivoSinCosto, 83: MotivoCostoAlmacen, 84: MotivoSinExistencia} {
		if g := motivo(p, TablaDetalles, id); g != m {
			t.Errorf("detalle %d: %q, se esperaba %q", id, g, m)
		}
	}
	if a := avisos(p); !strings.Contains(a, "se usa productos.precio_compra") || !strings.Contains(a, "distinto de productos.precio_compra") {
		t.Errorf("avisos: %s", a)
	}
}
