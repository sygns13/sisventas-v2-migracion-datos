package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"time"

	"github.com/sygns13/sisventas-v2-libs-go/config"
	"github.com/sygns13/sisventas-v2-libs-go/datos"

	"github.com/sygns13/sisventas-v2-migracion-datos/internal/identidad"
	"github.com/sygns13/sisventas-v2-migracion-datos/internal/legado"
	"github.com/sygns13/sisventas-v2-migracion-datos/internal/organizacion"
	"github.com/sygns13/sisventas-v2-migracion-datos/internal/snapshots"
)

// runOrganizacion: módulo organizacion (03-organizacion T10).
func runOrganizacion(args []string, out io.Writer) error {
	fs := flag.NewFlagSet("organizacion", flag.ContinueOnError)
	seco := fs.Bool("dry-run", false, "solo informa; no escribe en la BD ni en el IdP")
	verificar := fs.Bool("verificar", false, "al final, compara la BD y el IdP con el plan (con --dry-run: sin cargar)")
	salida := fs.String("salida", "salida", "carpeta de los informes y del mapa (ignorada por git)")
	timeout := fs.Duration("timeout", 5*time.Minute, "deadline de toda la corrida")
	if err := fs.Parse(args); err != nil {
		return err
	}
	ctx, cancel := contexto(*timeout)
	defer cancel()

	cfg, err := config.Load[ConfigOrganizacion]("SV_MIG")
	if err != nil {
		return err
	}
	db, err := abrirMySQL()
	if err != nil {
		return err
	}
	defer func() { _ = db.Close() }()
	d, err := legado.LeerOrganizacion(ctx, db)
	if err != nil {
		return err
	}
	pool, err := datos.Open(ctx, cfg.PGDSN)
	if err != nil {
		return err
	}
	defer pool.Close()
	destino := &organizacion.Destino{Pool: pool}
	cat, err := destino.Catalogo(ctx)
	if err != nil {
		return err
	}

	p := organizacion.Planificar(d, cat, time.Now().UTC())
	if err := organizacion.EscribirPlan(out, p); err != nil {
		return err
	}
	ruta, err := identidad.GuardarJSON(*salida, "organizacion-plan.json", p)
	if err != nil {
		return err
	}
	_, _ = fmt.Fprintf(out, "\nPlan: %s\n", ruta)
	if *seco && !*verificar {
		_, _ = fmt.Fprintln(out, "--dry-run: no se escribió nada.")
		return nil
	}

	idp, _, ts, err := clienteIdP()
	if err != nil {
		return err
	}
	var fallos int
	if !*seco {
		snaps, err := snapshots.Nuevo(cfg.GRPC, ts, cfg.GRPCTimeout)
		if err != nil {
			return err
		}
		defer func() { _ = snaps.Cerrar() }()
		res, err := organizacion.Cargar(ctx, idp, destino, snaps, p, organizacion.Opciones{})
		if e := organizacion.EscribirResultado(out, res); e != nil && err == nil {
			err = e
		}
		if e := guardarResultado(*salida, res); e != nil && err == nil {
			err = e
		}
		if err != nil {
			return err
		}
		fallos = len(res.Fallos)
	} else {
		_, _ = fmt.Fprintln(out, "--dry-run: no se escribió nada; se verifica el estado actual.")
	}

	if *verificar {
		if err := verificarOrganizacion(ctx, out, *salida, idp, destino, p); err != nil {
			return err
		}
	}
	if fallos > 0 {
		return fmt.Errorf("%d elementos fallaron", fallos)
	}
	return nil
}

func guardarResultado(dir string, res organizacion.Resultado) error {
	if _, err := identidad.GuardarJSON(dir, "organizacion-resultado.json", res); err != nil {
		return err
	}
	_, err := identidad.GuardarJSON(dir, "organizacion-mapa.json", res.Mapa)
	return err
}

func verificarOrganizacion(ctx context.Context, out io.Writer, dir string, idp organizacion.LectorIdP, bd organizacion.Lector, p organizacion.Plan) error {
	v, err := organizacion.Verificar(ctx, idp, bd, p)
	if err != nil {
		return fmt.Errorf("verificación: %w", err)
	}
	if err := organizacion.EscribirVerificacion(out, v); err != nil {
		return err
	}
	if _, err := identidad.GuardarJSON(dir, "organizacion-verificacion.json", v); err != nil {
		return err
	}
	if !v.OK {
		return fmt.Errorf("verificación en rojo")
	}
	return nil
}
