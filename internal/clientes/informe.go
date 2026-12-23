package clientes

import (
	"fmt"
	"io"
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

// EscribirPlan: informe legible del plan (a cargar, documentos inválidos,
// exclusiones con motivo, avisos y bloqueos). Lleva datos personales: va a la
// consola y a salida/, nunca al log.
func EscribirPlan(w io.Writer, p Plan) error {
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	t := &escritor{w: tw}
	t.f("CONTEOS\tleídas\tmigradas\texcluidas\n\t%d\t%d\t%d\n", p.Conteo.Leidas, p.Conteo.Migradas, p.Conteo.Excluidas)
	for _, e := range p.Empresas {
		t.f("\nEMPRESA %d (cliente por defecto del legado → \"%s\": %s)\n", e.LegacyID, VariosNombre, num(e.VariosLegacyID))
		t.f("CLIENTES\tlegacy\ttipo\tnúmero\tnombre\tcorreos\tactivo\n")
		for _, c := range e.Clientes {
			t.f("\t%d\t%s\t%s\t%s\t%s\t%s\n", c.LegacyID, c.TipoDocumento, c.Numero, c.Nombre, strings.Join(c.Correos, ", "), siNo(c.Activo))
		}
	}
	t.f("\nDOCUMENTOS INVÁLIDOS (se migran inactivos)\tlegacy\ttipo\tnúmero\tnombre\tmotivo\n")
	for _, x := range p.Invalidos {
		t.f("\t%d\t%s\t%s\t%s\t%s\n", x.LegacyID, x.TipoDocumento, x.Numero, x.Nombre, x.Motivo)
	}
	t.f("\nEXCLUIDOS\tlegacy\tmotivo\n")
	for _, x := range p.Excluidos {
		t.f("\t%d\t%s\n", x.LegacyID, x.Motivo)
	}
	t.f("\nAVISOS\tlegacy\tnota\n")
	for _, a := range p.Avisos {
		t.f("\t%d\t%s\n", a.LegacyID, a.Nota)
	}
	for _, e := range p.Empresas {
		for _, b := range e.Bloqueos {
			t.f("\nBLOQUEO empresa %d (no se carga): %s\n", e.LegacyID, b)
		}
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
	e.f("\nCarga: clientes +%d ~%d, \"%s\" +%d (enlazados %d) → %d cambios; %d páginas de ClientesSnapshot encoladas\n",
		b.Creados, b.Actualizados, VariosNombre, b.VariosCreados, b.VariosEnlazados, b.Total(), r.SnapshotsEncolados)
	if b.Total() == 0 && len(r.Fallos) == 0 {
		e.f("Sin cambios: la BD ya coincide con el plan.\n")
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

func siNo(b bool) string {
	if b {
		return "sí"
	}
	return "no"
}
