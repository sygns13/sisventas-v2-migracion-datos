package precios

import (
	"fmt"
	"io"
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

// EscribirPlan: informe legible del plan (listas con sus precios, ventas de
// muestra, derivados que cambian, exclusiones con motivo, avisos y bloqueos).
func EscribirPlan(w io.Writer, p Plan) error {
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	t := &escritor{w: tw}
	t.f("CONTEOS\tleídas\tmigradas\texcluidas\ndetalle_unidad_productos\t%d\t%d\t%d\n", p.Conteo.Leidas, p.Conteo.Migradas, p.Conteo.Excluidas)
	for _, e := range p.Empresas {
		t.f("\nEMPRESA %d (vigencia: %s)\n", e.LegacyID, e.OrigenFecha)
		for _, l := range e.Listas {
			t.f("LISTA %q desde %s, deriva por factor: %s\tdetalle\tproducto\tunidad de venta\tprecio con IGV\n", l.Nombre, l.VigenteDesde, siNo(l.DerivarPorFactor))
			for _, it := range l.Items {
				t.f("\t%d\t%d\t%d\t%s\n", it.DetalleID, it.ProductoID, it.UnidadID, it.Valor)
			}
		}
		t.f("VENTAS DE MUESTRA\tventa\tfecha\talmacén\tlíneas\ttotal sin ICBPER\n")
		for _, m := range e.Muestra {
			t.f("\t%d\t%s\t%d\t%d\t%s\n", m.LegacyID, m.Fecha, m.AlmacenID, len(m.Lineas), m.Total)
		}
		t.f("DERIVADOS QUE CAMBIAN (%d de %d)\tproducto\tunidad\tfactor\tlegado\tv2\n", len(e.Derivados), e.Derivables)
		for _, d := range e.Derivados {
			t.f("\t%d\t%s\t%s\t%s\t%s\n", d.ProductoID, d.Unidad, d.Factor, d.Legado, d.V2)
		}
	}
	t.f("\nEXCLUIDOS\tdetalle\tmotivo\tdatos\n")
	for _, x := range p.Excluidos {
		t.f("\t%d\t%s\t%s\n", x.LegacyID, x.Motivo, x.Detalle)
	}
	t.f("\nAVISOS\ttabla\tlegacy\tnota\n")
	for _, a := range p.Avisos {
		t.f("\t%s\t%d\t%s\n", a.Tabla, a.LegacyID, a.Nota)
	}
	for _, b := range p.Bloqueos {
		t.f("\nBLOQUEO (no se carga nada): %s\n", b)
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
	e.f("\nCarga: listas +%d ~%d, precios +%d ~%d → %d cambios; %d páginas de PreciosSnapshot encoladas\n",
		b.ListasCreadas, b.ListasActualizadas, b.ItemsCreados, b.ItemsActualizados, b.Total(), r.SnapshotsEncolados)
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
