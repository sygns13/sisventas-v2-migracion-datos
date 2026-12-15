package identidad

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"text/tabwriter"
)

// escritor guarda el primer error de escritura (errcheck sin ruido).
type escritor struct {
	w   io.Writer
	err error
}

func (e *escritor) f(format string, args ...any) {
	if e.err == nil {
		_, e.err = fmt.Fprintf(e.w, format, args...)
	}
}

// EscribirPlan: informe legible del plan (H-IDN-08: a cargar, roles v2,
// organización, excluidos con motivo y emails duplicados).
func EscribirPlan(w io.Writer, p Plan) error {
	r := p.Resumen()
	e := &escritor{w: w}
	e.f("Identidad: %d usuarios leídos → %d a cargar (%d platform-admin, %d de empresa), %d excluidos, %d emails duplicados, %d organizaciones\n\n",
		r["usuarios_leidos"], r["usuarios_a_cargar"], r["platform_admin"], r["usuarios_de_empresa"], r["excluidos"], r["emails_duplicados"], r["organizaciones"])
	if e.err != nil {
		return e.err
	}

	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	t := &escritor{w: tw}
	t.f("ORGANIZACIONES\tlegacy\truc\tnombre\n")
	for _, x := range p.Empresas {
		t.f("\t%d\t%s\t%s\n", x.LegacyID, x.RUC, x.Nombre)
	}
	t.f("\nA CARGAR\tlegacy\temail\tnombre\thabilitado\troles v2\tnotas\n")
	for _, u := range p.Usuarios {
		t.f("\t%s\t%s\t%s\t%s\t%s\t%s\n", legacyIDs(u.LegacyUserIDs), u.Email,
			strings.TrimSpace(u.Nombre+" "+u.Apellido), siNo(u.Habilitado), rolesV2(u), strings.Join(u.Notas, "; "))
	}
	t.f("\nEXCLUIDOS\tlegacy\temail\ttipo_user\tmotivo\n")
	for _, x := range p.Excluidos {
		t.f("\t%d\t%s\t%d\t%s\n", x.LegacyUserID, vacio(x.Email), x.TipoUserID, x.Motivo)
	}
	t.f("\nDUPLICADOS\temail\tlegacy\tresultado\n")
	for _, d := range p.Duplicados {
		t.f("\t%s\t%s\t%s\n", d.Email, legacyIDs(d.LegacyUserIDs), d.Resultado)
	}
	if t.err != nil {
		return t.err
	}
	return tw.Flush()
}

// EscribirResultado: resumen de la carga real.
func EscribirResultado(w io.Writer, r Resultado) error {
	e := &escritor{w: w}
	e.f("\nCarga: organizaciones +%d ~%d, grupos +%d (roles +%d), usuarios +%d ~%d, membresías +%d, grupos de usuario +%d -%d, platform-admin +%d -%d → %d cambios\n",
		r.OrganizacionesCreadas, r.OrganizacionesActualizadas, r.GruposCreados, r.RolesDeGrupoAsignados,
		r.UsuariosCreados, r.UsuariosActualizados, r.MembresiasAgregadas, r.GruposAgregados, r.GruposQuitados,
		r.PlatformAdminAsignados, r.PlatformAdminQuitados, r.Cambios())
	if r.Cambios() == 0 && len(r.Fallos) == 0 {
		e.f("Sin cambios: el IdP ya coincide con el plan.\n")
	}
	for _, f := range r.Fallos {
		e.f("FALLO %s: %s\n", f.Que, f.Motivo)
	}
	if r.UsuariosCreados > 0 {
		e.f("Los usuarios nuevos tienen la contraseña de SV_MIG_CLAVE_PRUEBA (.env; no se imprime), sin cambio obligatorio (R148).\n")
	}
	return e.err
}

// GuardarJSON escribe v en dir/nombre (0600; dir 0700).
func GuardarJSON(dir, nombre string, v any) (string, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return "", err
	}
	ruta := filepath.Join(dir, nombre)
	return ruta, os.WriteFile(ruta, append(b, '\n'), 0o600)
}

func rolesV2(u UsuarioPlan) string {
	if u.Plataforma {
		return PlatformAdmin
	}
	var partes []string
	for _, m := range u.Membresias {
		partes = append(partes, fmt.Sprintf("empresa %d: %s", m.LegacyEmpresaID, strings.Join(m.Roles, ",")))
	}
	return strings.Join(partes, " | ")
}

func legacyIDs(ids []int64) string {
	s := make([]string, len(ids))
	for i, id := range slices.Clone(ids) {
		s[i] = fmt.Sprint(id)
	}
	return strings.Join(s, ",")
}

func siNo(b bool) string {
	if b {
		return "sí"
	}
	return "no"
}

func vacio(s string) string {
	if s == "" {
		return "(vacío)"
	}
	return s
}
