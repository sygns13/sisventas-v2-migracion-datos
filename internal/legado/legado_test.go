package legado

import (
	"regexp"
	"slices"
	"strings"
	"testing"
)

var (
	reAlias = regexp.MustCompile(`\b(?:from|join)\s+([a-z_]+)\s+([a-z0-9]+)\b`)
	reRef   = regexp.MustCompile("\\b([a-z0-9]+)\\.`?([a-z0-9_]+)`?")
)

// consultas: las de todos los módulos.
func consultas() map[string]string {
	out := map[string]string{}
	for modulo, qs := range map[string]map[string]string{"organizacion": ConsultasOrganizacion, "catalogo": ConsultasCatalogo,
		"clientes": ConsultasClientes, "precios": ConsultasPrecios, "inventario": ConsultasInventario} {
		for n, q := range qs {
			out[modulo+"/"+n] = q
		}
	}
	return out
}

// Las consultas fijas no leen credenciales (02-identidad T7, design §6.4;
// 03-organizacion T10): son un solo SELECT, sin "*", toda columna va
// calificada con el alias de su tabla y está en Columnas.
func TestConsultas_SinCredenciales(t *testing.T) {
	for nombre, q := range consultas() {
		bajo := strings.ToLower(q)
		if !strings.HasPrefix(strings.TrimSpace(bajo), "select ") {
			t.Errorf("%s: no empieza con SELECT", nombre)
		}
		for _, p := range []string{"*", ";", "insert", "update", "delete", "replace", "into", " for update", "lock"} {
			if strings.Contains(bajo, p) {
				t.Errorf("%s: contiene %q", nombre, p)
			}
		}
		for _, p := range ColumnasProhibidas {
			if regexp.MustCompile(`\b` + p + `\b`).MatchString(bajo) {
				t.Errorf("%s: menciona la columna prohibida %s", nombre, p)
			}
		}
		alias := map[string]string{}
		for _, m := range reAlias.FindAllStringSubmatch(bajo, -1) {
			if _, ok := Columnas[m[1]]; !ok {
				t.Errorf("%s: tabla sin columnas permitidas: %s", nombre, m[1])
			}
			alias[m[2]] = m[1]
		}
		refs := reRef.FindAllStringSubmatch(bajo, -1)
		if len(refs) == 0 {
			t.Fatalf("%s: sin columnas calificadas", nombre)
		}
		for _, m := range refs {
			tabla, ok := alias[m[1]]
			if !ok {
				t.Errorf("%s: alias desconocido %q", nombre, m[0])
				continue
			}
			if !slices.Contains(Columnas[tabla], m[2]) {
				t.Errorf("%s: %s.%s no está en Columnas", nombre, tabla, m[2])
			}
		}
	}
}

// Todas las consultas del paquete están en ConsultasOrganizacion,
// ConsultasCatalogo, ConsultasClientes, ConsultasPrecios o ConsultasInventario (la prueba de arriba las revisa a todas).
func TestConsultas_Registradas(t *testing.T) {
	todas := []string{ConsultaUsuarios, ConsultaEmpresas, ConsultaEmpresasOrg, ConsultaAlmacenes, ConsultaConfigs,
		ConsultaPerfiles, ConsultaUsuariosAlmacen, ConsultaTiposDocumento, ConsultaDistritos, ConsultaPrimeraVenta,
		ConsultaCategorias, ConsultaMarcas, ConsultaPresentaciones, ConsultaUnidades, ConsultaProductos, ConsultaDetallesUnidad,
		ConsultaClientes, ConsultaPreciosProducto, ConsultaPreciosDetalle, ConsultaVentasEmitidas, ConsultaLineasEmitidas,
		ConsultaStocks, ConsultaLotes, ConsultaRetiros, ConsultaCostosProducto, ConsultaCostosDetalle}
	for _, q := range todas {
		found := false
		for _, r := range consultas() {
			found = found || r == q
		}
		if !found {
			t.Errorf("consulta sin registrar: %.40s…", q)
		}
	}
}

// Ninguna columna permitida es de credenciales.
func TestColumnas_SinProhibidas(t *testing.T) {
	for tabla, cols := range Columnas {
		for _, c := range cols {
			if slices.Contains(ColumnasProhibidas, c) {
				t.Errorf("%s.%s es una credencial", tabla, c)
			}
		}
	}
}
