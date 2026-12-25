package catalogo

import (
	"bytes"
	"slices"
	"strings"
	"testing"

	"github.com/sygns13/sisventas-v2-migracion-datos/internal/legado"
)

func i(n int) *int         { return &n }
func i64(n int64) *int64   { return &n }
func f(n float64) *float64 { return &n }

var catPrueba = Catalogo{
	Unidades:     map[string]bool{"NIU": true, "BX": true, "PK": true, "C62": false},
	Afectaciones: map[string]bool{"10": true, "20": true, "30": true},
}

func maestro(id int64, nombre string, empresa *int64, activo, borrado int) legado.Maestro {
	return legado.Maestro{ID: id, Nombre: nombre, EmpresaID: empresa, Activo: i(activo), Borrado: i(borrado)}
}

func unidad(id int64, nombre, abr string, cant float64, borrado int) legado.Unidad {
	return legado.Unidad{Maestro: maestro(id, nombre, i64(1), 1, borrado), Abreviatura: abr, Cantidad: f(cant)}
}

func detalle(id, producto, unidad, almacen int64, codigo string) legado.DetalleUnidad {
	return legado.DetalleUnidad{ID: id, ProductoID: i64(producto), UnidadID: i64(unidad), AlmacenID: i64(almacen), Codigo: codigo, Activo: i(1), Borrado: i(0)}
}

func producto(id int64, codigo, nombre string) legado.Producto {
	return legado.Producto{ID: id, EmpresaID: i64(1), Codigo: codigo, Nombre: nombre, CategoriaID: i64(1), MarcaID: i64(1),
		PresentacionID: i64(1), AfectoIGV: i(1), Activo: i(1), Borrado: i(0)}
}

// base: una empresa con los maestros por defecto del legado y dos unidades.
func base() (legado.DatosCatalogo, []UnidadMapeo) {
	d := legado.DatosCatalogo{
		Empresas:       []legado.Empresa{{ID: 1, Borrado: i(0)}},
		Categorias:     []legado.Maestro{maestro(1, "GENERAL", i64(1), 1, 2)},
		Marcas:         []legado.Maestro{maestro(1, "SIN MARCA", i64(1), 1, 2), maestro(2, "Gloria", i64(1), 1, 0)},
		Presentaciones: []legado.Maestro{maestro(1, "GENERAL", i64(1), 1, 2), maestro(2, "Botella", i64(1), 0, 0)},
		Unidades:       []legado.Unidad{unidad(1, "Unidad", "Und.", 1, 0), unidad(4, "Caja X6", "Cja", 6, 0)},
	}
	m := []UnidadMapeo{
		{LegacyID: 1, Nombre: "Unidad", Abreviatura: "Und.", Factor: "1", Accion: AccionMigrar, CodigoSunat: "NIU", Motivo: "x", Revisado: true},
		{LegacyID: 4, Nombre: "Caja X6", Abreviatura: "Cja", Factor: "6", Accion: AccionMigrar, CodigoSunat: "BX", Motivo: "x", Revisado: true},
	}
	return d, m
}

func motivos(p Plan) map[string]string {
	out := map[string]string{}
	for _, x := range p.Excluidos {
		out[x.Tabla+" "+itoa(x.LegacyID)] = x.Motivo
	}
	return out
}

func avisos(p Plan) string {
	var b strings.Builder
	for _, a := range p.Avisos {
		b.WriteString(a.Tabla + " " + itoa(a.LegacyID) + ": " + a.Nota + "\n")
	}
	return b.String()
}

func comprobarConteos(t *testing.T, p Plan) {
	t.Helper()
	for tabla, c := range p.Conteos {
		if c.Leidas != c.Migradas+c.SoloMapa+c.Excluidas {
			t.Errorf("%s no cuadra: %+v", tabla, *c)
		}
	}
}

func TestPlanificar_Maestros(t *testing.T) {
	d, m := base()
	d.Categorias = append(d.Categorias,
		maestro(2, "Bebidas", i64(1), 0, 0), maestro(3, "BEBIDAS", i64(1), 1, 0), maestro(4, "x", i64(1), 1, 1),
		maestro(5, "x", i64(2), 1, 0), maestro(6, "x", nil, 1, 0), maestro(7, "", i64(1), 1, 0))
	p := Planificar(d, m, catPrueba)
	comprobarConteos(t, p)
	want := []MaestroPlan{{1, "GENERAL", true}, {2, "Bebidas", false}, {3, "BEBIDAS-3", true}}
	if got := p.Empresas[0].Categorias; !slices.Equal(got, want) {
		t.Errorf("categorías = %+v", got)
	}
	if got := p.Empresas[0].Marcas; len(got) != 1 || got[0].LegacyID != 2 {
		t.Errorf("marcas = %+v (la de borrado = 2 no se migra, R361)", got)
	}
	for k, w := range map[string]string{
		"tipo_productos 4": MotivoBorrado, "tipo_productos 5": MotivoEmpresaNoMigrada, "tipo_productos 6": MotivoSinEmpresa,
		"tipo_productos 7": MotivoSinNombre, "marcas 1": MotivoPorDefecto, "presentacions 1": MotivoPorDefecto,
	} {
		if got := motivos(p)[k]; got != w {
			t.Errorf("%s: %q, quiero %q", k, got, w)
		}
	}
	if len(p.Bloqueos) != 0 {
		t.Errorf("bloqueos = %v", p.Bloqueos)
	}
}

func TestPlanificar_MapeoBloquea(t *testing.T) {
	casos := map[string]struct {
		cambia func(d *legado.DatosCatalogo, m []UnidadMapeo) []UnidadMapeo
		quiere string
	}{
		"sin revisar":    {func(_ *legado.DatosCatalogo, m []UnidadMapeo) []UnidadMapeo { m[0].Revisado = false; return m }, "sin revisado"},
		"falta una":      {func(_ *legado.DatosCatalogo, m []UnidadMapeo) []UnidadMapeo { return m[:1] }, "unidad 4 (Caja X6): no está en el mapeo"},
		"inactivo":       {func(_ *legado.DatosCatalogo, m []UnidadMapeo) []UnidadMapeo { m[0].CodigoSunat = "C62"; return m }, "C62 no está activo"},
		"inexistente":    {func(_ *legado.DatosCatalogo, m []UnidadMapeo) []UnidadMapeo { m[0].CodigoSunat = "QQQ"; return m }, "QQQ no está activo"},
		"factor cambió":  {func(d *legado.DatosCatalogo, m []UnidadMapeo) []UnidadMapeo { d.Unidades[1].Cantidad = f(12); return m }, "el legado cambió"},
		"nombre cambió":  {func(d *legado.DatosCatalogo, m []UnidadMapeo) []UnidadMapeo { d.Unidades[1].Nombre = "Otra"; return m }, "el legado cambió"},
		"migra borradas": {func(d *legado.DatosCatalogo, m []UnidadMapeo) []UnidadMapeo { d.Unidades[1].Borrado = i(1); return m }, "borrada"},
	}
	for nombre, c := range casos {
		t.Run(nombre, func(t *testing.T) {
			d, m := base()
			m = c.cambia(&d, m)
			p := Planificar(d, m, catPrueba)
			if len(p.Bloqueos) == 0 || !strings.Contains(strings.Join(p.Bloqueos, "\n"), c.quiere) {
				t.Errorf("bloqueos = %v, quiero %q", p.Bloqueos, c.quiere)
			}
		})
	}
	t.Run("sobra una: solo avisa", func(t *testing.T) {
		d, m := base()
		d.Unidades = d.Unidades[:1]
		if p := Planificar(d, m, catPrueba); len(p.Bloqueos) != 0 || !strings.Contains(avisos(p), "no en el legado") {
			t.Errorf("bloqueos %v, avisos %s", p.Bloqueos, avisos(p))
		}
	})
}

func TestPlanificar_Productos(t *testing.T) {
	d, m := base()
	p1 := producto(1, "A1", "Leche")
	p1.MarcaID, p1.PresentacionID, p1.Composicion, p1.Ubicacion = i64(2), i64(2), "Entera", "E1"
	p1.AfectoISC, p1.TipoTasaISC, p1.TasaISC, p1.ActivoLotes, p1.StockMinimo = i(1), i(1), f(10), i(1), f(2.5)
	p2 := producto(2, "A2", "Agua")
	p2.AfectoIGV, p2.AfectoISC, p2.TipoTasaISC, p2.TasaISC = i(0), i(1), i(2), f(0.75)
	p3 := producto(3, "a1", "AGUA") // código y combinación repetidos
	p3.AfectoIGV, p3.AfectoISC, p3.TipoTasaISC, p3.TasaISC, p3.MarcaID = i(2), i(1), i(1), f(150), i64(99)
	borrado, sinIGV, sinBase, sinCat, sinCod := producto(4, "x", "x"), producto(5, "x5", "x"), producto(6, "x6", "x"), producto(7, "x7", "x"), producto(8, "", "x")
	borrado.Borrado, sinIGV.AfectoIGV, sinCat.CategoriaID = i(1), i(9), i64(50)
	d.Productos = []legado.Producto{p1, p2, p3, borrado, sinIGV, sinBase, sinCat, sinCod}
	d.Detalles = []legado.DetalleUnidad{
		detalle(1, 1, 4, 0, "BAR6"), detalle(2, 1, 1, 0, "A1"), detalle(3, 2, 1, 0, "bar6"), detalle(4, 3, 1, 0, "A2"),
		detalle(5, 4, 1, 0, ""), detalle(6, 5, 1, 0, ""), detalle(7, 6, 4, 0, ""), detalle(8, 7, 1, 0, ""), detalle(9, 8, 1, 0, ""),
		detalle(10, 1, 4, 7, "ALM"), detalle(11, 2, 4, 7, "ALM"), detalle(12, 1, 1, 0, "otra"), detalle(13, 1, 77, 0, ""),
		detalle(14, 404, 1, 0, ""),
	}
	d.Detalles[1].Activo = i(0) // base inactiva
	p := Planificar(d, m, catPrueba)
	comprobarConteos(t, p)
	ps := p.Empresas[0].Productos
	if len(ps) != 3 {
		t.Fatalf("productos = %+v", ps)
	}
	a := ps[0]
	if a.Descripcion != "Entera" || a.AfectacionIGV != "10" || a.ISCSistema != "01" || a.ISCTasa != "10" || a.ISCMonto != "" ||
		!a.ControlaLotes || a.StockMinimo != "2.5" || *a.MarcaID != 2 || *a.PresentacionID != 2 {
		t.Errorf("producto 1 = %+v", a)
	}
	if want := []UnidadVentaPlan{{2, 1, "1", true, "A1", true}, {1, 4, "6", false, "BAR6", true}}; !slices.Equal(a.Unidades, want) {
		t.Errorf("unidades del producto 1 = %+v (la base primero y activa)", a.Unidades)
	}
	b := ps[1]
	if b.AfectacionIGV != "30" || b.ISCSistema != "02" || b.ISCMonto != "0.75" || b.ISCTasa != "" || b.MarcaID != nil || b.PresentacionID != nil {
		t.Errorf("producto 2 = %+v", b)
	}
	if b.Unidades[0].CodigoBarras != "" {
		t.Error("código de barras repetido (sin distinguir mayúsculas) debe quedar vacío")
	}
	c := ps[2]
	if c.Codigo != "a1-3" || c.Nombre != "AGUA-3" || c.AfectacionIGV != "20" || c.ISCSistema != "" || c.MarcaID != nil {
		t.Errorf("producto 3 = %+v", c)
	}
	if c.Unidades[0].CodigoBarras != "" {
		t.Error("código de barras igual al código de otro producto debe quedar vacío (R340)")
	}
	if want := []DetalleAlmacen{{10, 7, 1, "ALM"}}; !slices.Equal(p.Empresas[0].DetallesAlmacen, want) {
		t.Errorf("solo mapa = %+v", p.Empresas[0].DetallesAlmacen)
	}
	for k, w := range map[string]string{
		"productos 4": MotivoBorrado, "productos 5": MotivoAfectacion, "productos 6": MotivoSinBase, "productos 7": MotivoSinCategoria,
		"productos 8": MotivoSinCodigo, "detalle_unidad_productos 7": MotivoProductoNoMigrado, "detalle_unidad_productos 11": MotivoSinUnidadGeneral,
		"detalle_unidad_productos 12": MotivoRepetida, "detalle_unidad_productos 13": MotivoUnidadNoMigrada,
		"detalle_unidad_productos 14": MotivoProductoNoMigrado,
	} {
		if got := motivos(p)[k]; got != w {
			t.Errorf("%s: %q, quiero %q", k, got, w)
		}
	}
	for _, w := range []string{"maestro inactivo: Botella", "se migra sin ISC", "marca 99 no migrada", "unidad base inactiva", `"A2" ya usado`} {
		if !strings.Contains(avisos(p), w) {
			t.Errorf("falta el aviso %q en:\n%s", w, avisos(p))
		}
	}
	var out bytes.Buffer
	if err := EscribirPlan(&out, p); err != nil || !strings.Contains(out.String(), "02: 0.75") {
		t.Errorf("informe: %v\n%s", err, out.String())
	}
}

func TestDecimal(t *testing.T) {
	for _, c := range []struct {
		v      *float64
		s      string
		exacto bool
	}{{nil, "", true}, {f(0), "0", true}, {f(10), "10", true}, {f(0.5), "0.5", true}, {f(100), "100", true},
		{f(1.0 / 3), "0.333333", false}, {f(-1), "", false}, {f(1e12), "", false}} {
		if s, ok := legado.Decimal(c.v); s != c.s || ok != c.exacto {
			t.Errorf("decimal(%v) = %q %v", c.v, s, ok)
		}
	}
}

// El CSV versionado: bien formado, las 11 filas revisadas por el usuario y códigos activos (2026-12-22).
func TestMapeoVersionado(t *testing.T) {
	m, err := LeerMapeoArchivo("../../mapeos/unidades-sunat.csv")
	if err != nil {
		t.Fatal(err)
	}
	codigos := map[int64]string{}
	for _, u := range m {
		if !u.Revisado {
			t.Errorf("unidad %d sin revisar", u.LegacyID)
		}
		if u.Accion == AccionMigrar {
			codigos[u.LegacyID] = u.CodigoSunat
		}
	}
	if len(m) != 11 || len(codigos) != 4 || codigos[1] != "NIU" || codigos[4] != "BX" || codigos[7] != "BX" || codigos[8] != "PK" {
		t.Errorf("mapeo = %d filas, %v", len(m), codigos)
	}
}

func TestLeerMapeo_Errores(t *testing.T) {
	cab := strings.Join(cabeceraMapeo, ",") + "\n"
	for nombre, c := range map[string]string{
		"vacío": "", "cabecera": "a,b\n", "id": cab + "x,n,a,1,0,0,migrar,NIU,m,si\n",
		"repetido": cab + "1,n,a,1,0,0,migrar,NIU,m,si\n1,n,a,1,0,0,migrar,NIU,m,si\n",
		"acción":   cab + "1,n,a,1,0,0,otra,NIU,m,si\n",
		"sin cód":  cab + "1,n,a,1,0,0,migrar,,m,si\n",
		"con cód":  cab + "1,n,a,1,0,0,excluir,NIU,m,si\n",
		"motivo":   cab + "1,n,a,1,0,0,migrar,NIU,,si\n",
		"revisado": cab + "1,n,a,1,0,0,migrar,NIU,m,quizá\n",
		"columnas": cab + "1,n\n",
	} {
		if _, err := LeerMapeo(strings.NewReader(c)); err == nil {
			t.Errorf("%s: debe fallar", nombre)
		}
	}
	if _, err := LeerMapeoArchivo("no-existe.csv"); err == nil {
		t.Error("archivo inexistente: debe fallar")
	}
}
