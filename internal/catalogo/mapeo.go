package catalogo

import (
	"encoding/csv"
	"fmt"
	"io"
	"os"
	"slices"
	"strconv"
	"strings"
)

// Acciones de mapeos/unidades-sunat.csv.
const (
	AccionMigrar  = "migrar"
	AccionExcluir = "excluir"
)

// cabeceraMapeo: columnas del CSV, en orden. borrado y productos_vivos son
// informativas (para quien revisa).
var cabeceraMapeo = []string{"legacy_id", "nombre", "abreviatura", "factor", "borrado", "productos_vivos", "accion",
	"codigo_sunat", "motivo", "revisado"}

// UnidadMapeo: decisión sobre una unidad del legado (P-CAT-01, R357).
type UnidadMapeo struct {
	LegacyID    int64
	Nombre      string
	Abreviatura string
	Factor      string
	Accion      string
	CodigoSunat string
	Motivo      string
	Revisado    bool
}

// LeerMapeoArchivo lee el CSV versionado.
func LeerMapeoArchivo(ruta string) ([]UnidadMapeo, error) {
	f, err := os.Open(ruta) //nolint:gosec // G304: ruta del operador (--mapeo), CLI local
	if err != nil {
		return nil, fmt.Errorf("mapeo de unidades: %w", err)
	}
	defer func() { _ = f.Close() }()
	return LeerMapeo(f)
}

// LeerMapeo valida la forma del CSV: cabecera exacta, id único, acción
// conocida, código solo (y siempre) al migrar, revisado si/no.
func LeerMapeo(r io.Reader) ([]UnidadMapeo, error) {
	filas, err := csv.NewReader(r).ReadAll()
	if err != nil {
		return nil, fmt.Errorf("mapeo de unidades: %w", err)
	}
	if len(filas) == 0 || !slices.Equal(filas[0], cabeceraMapeo) {
		return nil, fmt.Errorf("mapeo de unidades: la cabecera debe ser %s", strings.Join(cabeceraMapeo, ","))
	}
	vistos := map[int64]bool{}
	out := make([]UnidadMapeo, 0, len(filas)-1)
	for i, f := range filas[1:] {
		for j := range f {
			f[j] = strings.TrimSpace(f[j])
		}
		mal := func(msg string) error { return fmt.Errorf("mapeo de unidades, línea %d: %s", i+2, msg) }
		id, err := strconv.ParseInt(f[0], 10, 64)
		if err != nil || id <= 0 {
			return nil, mal("legacy_id inválido")
		}
		if vistos[id] {
			return nil, mal("legacy_id repetido")
		}
		vistos[id] = true
		m := UnidadMapeo{LegacyID: id, Nombre: f[1], Abreviatura: f[2], Factor: f[3], Accion: f[6], CodigoSunat: f[7],
			Motivo: f[8], Revisado: f[9] == "si"}
		switch {
		case m.Accion != AccionMigrar && m.Accion != AccionExcluir:
			return nil, mal("accion debe ser migrar o excluir")
		case (m.Accion == AccionMigrar) != (m.CodigoSunat != ""):
			return nil, mal("codigo_sunat va solo, y siempre, con accion = migrar")
		case m.Motivo == "":
			return nil, mal("falta el motivo")
		case f[9] != "si" && f[9] != "no":
			return nil, mal("revisado debe ser si o no")
		}
		out = append(out, m)
	}
	return out, nil
}
