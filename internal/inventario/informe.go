package inventario

import (
	"cmp"
	"fmt"
	"io"
	"text/tabwriter"
	"time"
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

// EscribirPlan: informe legible del plan.
func EscribirPlan(w io.Writer, p Plan) error {
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	t := &escritor{w: tw}
	t.f("CONTEOS\tleídas\tmigradas\texcluidas\n")
	for _, tb := range Tablas {
		c := p.Conteos[tb]
		t.f("%s\t%d\t%d\t%d\n", tb, c.Leidas, c.Migradas, c.Excluidas)
	}
	for _, e := range p.Empresas {
		t.f("\nEMPRESA %d (costos sin IGV: %s %%)\n", e.LegacyID, e.TasaIGV)
		t.f("EXISTENCIAS\tproducto\talmacén\tstock legado\tfísico\tcosto promedio\n")
		for _, x := range e.Existencias {
			t.f("\t%d\t%d\t%s\t%s\t%s\n", x.ProductoID, x.AlmacenID, x.StockLegado, x.Fisico, cmp.Or(x.CostoPromedio, "—"))
		}
		t.f("LOTES\tlegacy\tproducto\talmacén\tcódigo\tingreso\tvence\tfísico\torden\tactivo\n")
		for _, l := range e.Lotes {
			t.f("\t%d\t%d\t%d\t%s\t%s\t%s\t%s\t%d\t%s\n", l.LegacyID, l.ProductoID, l.AlmacenID, l.Codigo, cmp.Or(l.FechaIngreso, "carga"),
				cmp.Or(l.FechaVencimiento, "—"), l.Fisico, l.Orden, siNo(l.Activo))
		}
		t.f("KARDEX\tregistrado (Lima)\ttipo\talmacén\tlegacy\tproducto\tlote\tcantidad\tsaldo\n")
		for _, d := range e.Documentos {
			cuando := "carga"
			if d.RegistradoEn != nil {
				cuando = d.RegistradoEn.In(lima).Format(time.DateTime)
			}
			for _, m := range d.Movimientos {
				t.f("\t%s\t%s\t%d\t%d\t%d\t%d\t%s\t%s\n", cuando, d.Tipo, d.AlmacenID, m.LegacyID, m.ProductoID, m.LoteID, m.Cantidad, m.Saldo)
			}
		}
		t.f("COSTOS DE REPOSICIÓN\tproducto\tunidad de venta\tlegado\tsin IGV\n")
		for _, c := range e.Costos {
			t.f("\t%d\t%d\t%s\t%s\n", c.ProductoID, c.DetalleID, c.ConIGV, c.Costo)
		}
	}
	t.f("\nEXCLUIDOS\ttabla\tlegacy\tmotivo\tdatos\n")
	for _, x := range p.Excluidos {
		t.f("\t%s\t%d\t%s\t%s\n", x.Tabla, x.LegacyID, x.Motivo, x.Detalle)
	}
	t.f("\nAVISOS\ttabla\tlegacy\tnota\n")
	for _, a := range p.Avisos {
		t.f("\t%s\t%d\t%s\n", a.Tabla, a.LegacyID, a.Nota)
	}
	for _, e := range p.Empresas {
		for _, b := range e.Bloqueos {
			t.f("\nBLOQUEO (la empresa %d no se carga): %s\n", e.LegacyID, b)
		}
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
	e.f("\nCarga: existencias +%d, lotes +%d, documentos +%d, movimientos +%d, costos +%d, tenants activados %d → %d cambios; %d páginas de InventarioSnapshot encoladas\n",
		b.Existencias, b.Lotes, b.Documentos, b.Movimientos, b.Costos, b.Activados, b.Total(), r.SnapshotsEncolados)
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
