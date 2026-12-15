package legado

import (
	"regexp"
	"slices"
	"strings"
	"testing"
)

// Las consultas fijas no leen credenciales (02-identidad T7, design §6.4):
// toda columna va calificada con su alias y está en Columnas; sin "*".
func TestConsultas_SinCredenciales(t *testing.T) {
	alias := map[string]string{"u": "users", "d": "datos_users", "d2": "datos_users", "e": "empresas"}
	ref := regexp.MustCompile(`\b([a-z0-9]+)\.([a-z_]+)\b`)
	for nombre, q := range map[string]string{"usuarios": ConsultaUsuarios, "empresas": ConsultaEmpresas} {
		bajo := strings.ToLower(q)
		if strings.Contains(bajo, "*") {
			t.Errorf("%s: usa *", nombre)
		}
		for _, p := range ColumnasProhibidas {
			if regexp.MustCompile(`\b` + p + `\b`).MatchString(bajo) {
				t.Errorf("%s: menciona la columna prohibida %s", nombre, p)
			}
		}
		refs := ref.FindAllStringSubmatch(bajo, -1)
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
