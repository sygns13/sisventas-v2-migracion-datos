package organizacion

import (
	"fmt"
	"io"
	"slices"
	"strings"
	"text/tabwriter"
)

// escritor guarda el primer error de escritura.
type escritor struct {
	w   io.Writer
	err error
}

func (e *escritor) f(format string, args ...any) {
	if e.err == nil {
		_, e.err = fmt.Fprintf(e.w, format, args...)
	}
}

// EscribirPlan: informe legible del plan (a cargar, exclusiones con motivo y
// avisos).
func EscribirPlan(w io.Writer, p Plan) error {
	r := p.Resumen()
	e := &escritor{w: w}
	e.f("Organización: %d empresas, %d establecimientos, %d usuarios de empresa; %d excluidos, %d avisos\n\n",
		r["empresas"], r["establecimientos"], r["usuarios"], r["excluidos"], r["avisos"])
	if e.err != nil {
		return e.err
	}
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	t := &escritor{w: tw}
	t.f("CONTEOS\ttabla\tleídas\tmigradas\texcluidas\n")
	tablas := make([]string, 0, len(p.Conteos))
	for k := range p.Conteos {
		tablas = append(tablas, k)
	}
	slices.Sort(tablas)
	for _, k := range tablas {
		c := p.Conteos[k]
		t.f("\t%s\t%d\t%d\t%d\n", k, c.Leidas, c.Migradas, c.Excluidas)
	}
	for _, x := range p.Empresas {
		t.f("\nEMPRESA\tlegacy\truc\trazón social\tubigeo\testado\tIGV\tdesde\n")
		t.f("\t%d\t%s\t%s\t%s\t%s\t%s\t%s (%s)\n", x.LegacyID, x.RUC, x.RazonSocial, x.Ubigeo, x.Estado,
			x.Tasa.Porcentaje, x.Tasa.VigenteDesde.Format("2006-01-02"), x.Tasa.Origen)
		t.f("MÓDULOS\t%s\n", modulosTexto(x.Modulos))
		t.f("PREFERENCIAS\tcopias %d, vista previa %s, formato %s, MFA admins %s\n", x.Preferencias.Copias,
			siNo(x.Preferencias.VistaPrevia), x.Preferencias.Formato, siNo(x.Preferencias.MFAObligatorioAdmins))
		t.f("ESTABLECIMIENTOS\tlegacy\tsunat\tcódigo\tnombre\tubigeo\tactivo\n")
		for _, s := range x.Establecimientos {
			t.f("\t%d\t%s\t%s\t%s\t%s\t%s\n", s.LegacyID, s.CodigoSunat, s.Codigo, s.Nombre, s.Ubigeo, siNo(s.Activo))
		}
		t.f("USUARIOS\tlegacy\temail\tnombre\troles\testado\testablecimientos\n")
		for _, u := range x.Usuarios {
			asig := "todos"
			if !u.Todos {
				asig = fmt.Sprint(u.Establecimientos)
			}
			t.f("\t%d\t%s\t%s\t%s\t%s\t%s\n", u.LegacyID, u.Email, strings.TrimSpace(u.Nombres+" "+u.Apellidos),
				strings.Join(u.Roles, ","), u.Estado, asig)
		}
	}
	t.f("\nEXCLUIDOS\ttabla\tlegacy\tmotivo\tdetalle\n")
	for _, x := range p.Excluidos {
		t.f("\t%s\t%s\t%s\t%s\n", x.Tabla, x.LegacyID, x.Motivo, x.Detalle)
	}
	t.f("\nAVISOS\ttabla\tlegacy\tnota\n")
	for _, a := range p.Avisos {
		t.f("\t%s\t%s\t%s\n", a.Tabla, a.LegacyID, a.Nota)
	}
	if t.err != nil {
		return t.err
	}
	return tw.Flush()
}

// EscribirResultado: resumen de la carga real.
func EscribirResultado(w io.Writer, r Resultado) error {
	e := &escritor{w: w}
	b := r.BD
	e.f("\nCarga: IdP organizaciones +%d ~%d, grupos +%d (roles +%d); BD empresas +%d ~%d, establecimientos +%d ~%d, "+
		"tasas +%d, módulos +%d ~%d, preferencias +%d ~%d, usuarios +%d ~%d, asignaciones +%d -%d → %d cambios; "+
		"%d OrganizacionSnapshot encolados\n",
		r.OrganizacionesCreadas, r.OrganizacionesActualizadas, r.GruposCreados, r.RolesDeGrupoAsignados,
		b.EmpresasCreadas, b.EmpresasActualizadas, b.EstablecimientosCreados, b.EstablecimientosActualizados, b.TasasCreadas,
		b.ModulosCreados, b.ModulosActualizados, b.PreferenciasCreadas, b.PreferenciasActualizadas, b.UsuariosCreados,
		b.UsuariosActualizados, b.AsignacionesAgregadas, b.AsignacionesQuitadas, r.Cambios(), r.SnapshotsEncolados)
	if r.Cambios() == 0 && len(r.Fallos) == 0 {
		e.f("Sin cambios: la BD y el IdP ya coinciden con el plan.\n")
	}
	for _, a := range r.Avisos {
		e.f("AVISO %s %s: %s\n", a.Tabla, a.LegacyID, a.Nota)
	}
	for _, f := range r.Fallos {
		e.f("FALLO %s: %s\n", f.Que, f.Motivo)
	}
	return e.err
}

// EscribirVerificacion: informe de --verificar.
func EscribirVerificacion(w io.Writer, v Verificacion) error {
	e := &escritor{w: w}
	e.f("\nVerificación:\n")
	for _, c := range v.Chequeos {
		marca := "OK  "
		if !c.OK {
			marca = "FALLA"
		}
		e.f("  [%s] %s\n", marca, c.Nombre)
		for _, d := range c.Detalle {
			e.f("          %s\n", d)
		}
	}
	if v.OK {
		e.f("Resultado: VERDE\n")
	} else {
		e.f("Resultado: ROJO\n")
	}
	return e.err
}

func modulosTexto(m Modulos) string {
	var partes []string
	for _, x := range m.Lista() {
		partes = append(partes, fmt.Sprintf("%s %s", x.Modulo, siNo(x.Habilitado)))
	}
	return strings.Join(partes, ", ")
}

func siNo(b bool) string {
	if b {
		return "sí"
	}
	return "no"
}
