package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"time"

	"github.com/google/uuid"

	"github.com/sygns13/sisventas-v2-libs-go/config"
	"github.com/sygns13/sisventas-v2-libs-go/datos"

	"github.com/sygns13/sisventas-v2-migracion-datos/internal/catalogo"
	"github.com/sygns13/sisventas-v2-migracion-datos/internal/identidad"
	"github.com/sygns13/sisventas-v2-migracion-datos/internal/legado"
	"github.com/sygns13/sisventas-v2-migracion-datos/internal/snapshots"
)

// ConfigCatalogo: destino del módulo catalogo.
type ConfigCatalogo struct {
	PGDSN       string        `env:"CAT_PG_DSN" required:"true"`
	GRPC        string        `env:"CAT_GRPC" default:"catalogo:9090"`
	GRPCTimeout time.Duration `env:"CAT_GRPC_TIMEOUT" default:"30s"`
}

// ConfigCatalogoVaciar: BD catalogo con el rol _owner (solo catalogo-vaciar).
type ConfigCatalogoVaciar struct {
	PGOwnerDSN string `env:"CAT_PG_OWNER_DSN" required:"true"`
}

// runCatalogo: módulo catalogo (04-catalogo T8).
func runCatalogo(args []string, out io.Writer) error {
	fs := flag.NewFlagSet("catalogo", flag.ContinueOnError)
	seco := fs.Bool("dry-run", false, "solo informa; no escribe en la BD")
	verificar := fs.Bool("verificar", false, "al final, compara la BD con el plan (con --dry-run: sin cargar)")
	mapeo := fs.String("mapeo", "mapeos/unidades-sunat.csv", "mapeo de unidades SUNAT revisado")
	salida := fs.String("salida", "salida", "carpeta de los informes y del mapa (ignorada por git)")
	timeout := fs.Duration("timeout", 5*time.Minute, "deadline de toda la corrida")
	if err := fs.Parse(args); err != nil {
		return err
	}
	ctx, cancel := contexto(*timeout)
	defer cancel()

	cfg, err := config.Load[ConfigCatalogo]("SV_MIG")
	if err != nil {
		return err
	}
	unidades, err := catalogo.LeerMapeoArchivo(*mapeo)
	if err != nil {
		return err
	}
	db, err := abrirMySQL()
	if err != nil {
		return err
	}
	defer func() { _ = db.Close() }()
	d, err := legado.LeerCatalogo(ctx, db)
	if err != nil {
		return err
	}
	pool, err := datos.Open(ctx, cfg.PGDSN)
	if err != nil {
		return err
	}
	defer pool.Close()
	destino := &catalogo.Destino{Pool: pool}
	cat, err := destino.Catalogo(ctx)
	if err != nil {
		return err
	}

	p := catalogo.Planificar(d, unidades, cat)
	if err := catalogo.EscribirPlan(out, p); err != nil {
		return err
	}
	ruta, err := identidad.GuardarJSON(*salida, "catalogo-plan.json", p)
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
		snaps, err := snapshots.NuevoCatalogo(cfg.GRPC, ts, cfg.GRPCTimeout)
		if err != nil {
			return err
		}
		defer func() { _ = snaps.Cerrar() }()
		res, err := catalogo.Cargar(ctx, idp, destino, snaps, p)
		if err != nil {
			return err
		}
		if err := catalogo.EscribirResultado(out, res); err != nil {
			return err
		}
		if _, err := identidad.GuardarJSON(*salida, "catalogo-resultado.json", res); err != nil {
			return err
		}
		if ruta, err = identidad.GuardarJSON(*salida, "catalogo-mapa.json", res.Mapa); err != nil {
			return err
		}
		_, _ = fmt.Fprintf(out, "Mapa legacy → v2: %s\n", ruta)
		fallos = len(res.Fallos)
	} else {
		_, _ = fmt.Fprintln(out, "--dry-run: no se escribió nada; se verifica el estado actual.")
	}

	if *verificar {
		if err := verificarCatalogo(ctx, out, *salida, idp, destino, p); err != nil {
			return err
		}
	}
	if fallos > 0 {
		return fmt.Errorf("%d elementos fallaron", fallos)
	}
	return nil
}

func verificarCatalogo(ctx context.Context, out io.Writer, dir string, idp catalogo.IdP, bd catalogo.Lector, p catalogo.Plan) error {
	v, err := catalogo.Verificar(ctx, idp, bd, p)
	if err != nil {
		return fmt.Errorf("verificación: %w", err)
	}
	if err := catalogo.EscribirVerificacion(out, v); err != nil {
		return err
	}
	if _, err := identidad.GuardarJSON(dir, "catalogo-verificacion.json", v); err != nil {
		return err
	}
	if !v.OK {
		return fmt.Errorf("verificación en rojo")
	}
	return nil
}

// runCatalogoVaciar: borra de la BD catalogo los tenants migrados (R364).
// Sin --si solo lista.
func runCatalogoVaciar(args []string, out io.Writer) error {
	fs := flag.NewFlagSet("catalogo-vaciar", flag.ContinueOnError)
	si := fs.Bool("si", false, "borra de verdad (sin él solo lista)")
	solo := fs.String("tenant", "", "solo este tenant_id (vacío = todos los migrados)")
	timeout := fs.Duration("timeout", time.Minute, "deadline de toda la corrida")
	if err := fs.Parse(args); err != nil {
		return err
	}
	var tid uuid.UUID
	if *solo != "" {
		var err error
		if tid, err = uuid.Parse(*solo); err != nil || tid == uuid.Nil {
			return fmt.Errorf("--tenant no es un UUID válido: %q", *solo)
		}
	}
	ctx, cancel := contexto(*timeout)
	defer cancel()
	cfg, err := config.Load[ConfigCatalogoVaciar]("SV_MIG")
	if err != nil {
		return err
	}
	pool, err := datos.Open(ctx, cfg.PGOwnerDSN)
	if err != nil {
		return err
	}
	defer pool.Close()
	ts, err := catalogo.Vaciar(ctx, pool, tid, *si)
	if werr := catalogo.EscribirVaciado(out, ts, *si && err == nil); werr != nil && err == nil {
		err = werr
	}
	return err
}
