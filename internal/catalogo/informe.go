package catalogo

import (
	"fmt"
	"io"
	"slices"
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

// EscribirPlan: informe legible del plan (a cargar, exclusiones con motivo,
// avisos y bloqueos).
func EscribirPlan(w io.Writer, p Plan) error {
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	t := &escritor{w: tw}
	t.f("CONTEOS\ttabla\tleídas\tmigradas\tsolo mapa\texcluidas\n")
	tablas := make([]string, 0, len(p.Conteos))
	for k := range p.Conteos {
		tablas = append(tablas, k)
	}
	slices.Sort(tablas)
	for _, k := range tablas {
		c := p.Conteos[k]
		t.f("\t%s\t%d\t%d\t%d\t%d\n", k, c.Leidas, c.Migradas, c.SoloMapa, c.Excluidas)
	}
	for _, e := range p.Empresas {
		t.f("\nEMPRESA %d\n", e.LegacyID)
		for _, x := range []struct {
			titulo string
			ms     []MaestroPlan
		}{{"CATEGORÍAS", e.Categorias}, {"MARCAS", e.Marcas}, {"PRESENTACIONES", e.Presentaciones}} {
			t.f("%s\tlegacy\tnombre\tactivo\n", x.titulo)
			for _, m := range x.ms {
				t.f("\t%d\t%s\t%s\n", m.LegacyID, m.Nombre, siNo(m.Activo))
			}
		}
		t.f("UNIDADES\tlegacy\tnombre\tabreviatura\tSUNAT\tfactor\tactivo\n")
		for _, u := range e.Unidades {
			t.f("\t%d\t%s\t%s\t%s\t%s\t%s\n", u.LegacyID, u.Nombre, u.Abreviatura, u.CodigoSunat, u.FactorSugerido, siNo(u.Activo))
		}
		t.f("PRODUCTOS\tlegacy\tcódigo\tnombre\tIGV\tISC\tlotes\tactivo\tunidades (unidad×factor)\n")
		for _, x := range e.Productos {
			isc := "—"
			if x.ISCSistema != "" {
				isc = x.ISCSistema + ": " + x.ISCTasa + x.ISCMonto
			}
			var us []string
			for _, u := range x.Unidades {
				us = append(us, fmt.Sprintf("%d×%s", u.UnidadID, u.Factor))
			}
			t.f("\t%d\t%s\t%s\t%s\t%s\t%s\t%s\t%v\n", x.LegacyID, x.Codigo, x.Nombre, x.AfectacionIGV, isc, siNo(x.ControlaLotes), siNo(x.Activo), us)
		}
		t.f("SOLO MAPA (precio por almacén, 06)\tlegacy\talmacén\tdetalle general\tcódigo que no se migra\n")
		for _, d := range e.DetallesAlmacen {
			t.f("\t%d\t%d\t%d\t%s\n", d.LegacyID, d.AlmacenID, d.GeneralID, d.CodigoUnidad)
		}
	}
	t.f("\nEXCLUIDOS\ttabla\tlegacy\tmotivo\tdetalle\n")
	for _, x := range p.Excluidos {
		t.f("\t%s\t%d\t%s\t%s\n", x.Tabla, x.LegacyID, x.Motivo, x.Detalle)
	}
	t.f("\nAVISOS\ttabla\tlegacy\tnota\n")
	for _, a := range p.Avisos {
		t.f("\t%s\t%d\t%s\n", a.Tabla, a.LegacyID, a.Nota)
	}
	if len(p.Bloqueos) > 0 {
		t.f("\nBLOQUEOS (no se puede cargar)\n")
		for _, b := range p.Bloqueos {
			t.f("\t%s\n", b)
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
	e.f("\nCarga: maestros +%d ~%d, unidades de medida +%d ~%d, productos +%d ~%d, unidades de venta +%d ~%d → %d cambios; "+
		"%d páginas de CatalogoSnapshot encoladas\n", b.MaestrosCreados, b.MaestrosActualizados, b.UnidadesCreadas,
		b.UnidadesActualizadas, b.ProductosCreados, b.ProductosActualizados, b.UnidadesVentaCreadas, b.UnidadesVentaModificadas,
		b.Total(), r.SnapshotsEncolados)
	if b.Total() == 0 && len(r.Fallos) == 0 {
		e.f("Sin cambios: la BD ya coincide con el plan.\n")
	}
	for _, a := range r.Avisos {
		e.f("AVISO %s\n", a)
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
