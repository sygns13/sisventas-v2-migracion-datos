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

	"github.com/sygns13/sisventas-v2-migracion-datos/internal/clientes"
	"github.com/sygns13/sisventas-v2-migracion-datos/internal/identidad"
	"github.com/sygns13/sisventas-v2-migracion-datos/internal/legado"
	"github.com/sygns13/sisventas-v2-migracion-datos/internal/snapshots"
)

// ConfigClientes: destino del módulo clientes.
type ConfigClientes struct {
	PGDSN       string        `env:"CLI_PG_DSN" required:"true"`
	GRPC        string        `env:"CLI_GRPC" default:"clientes:9090"`
	GRPCTimeout time.Duration `env:"CLI_GRPC_TIMEOUT" default:"30s"`
}

// ConfigClientesVaciar: BD clientes con el rol _owner (solo clientes-vaciar).
type ConfigClientesVaciar struct {
	PGOwnerDSN string `env:"CLI_PG_OWNER_DSN" required:"true"`
}

// runClientes: módulo clientes (05-clientes T8).
func runClientes(args []string, out io.Writer) error {
	fs := flag.NewFlagSet("clientes", flag.ContinueOnError)
	seco := fs.Bool("dry-run", false, "solo informa; no escribe en la BD")
	verificar := fs.Bool("verificar", false, "al final, compara la BD con el plan (con --dry-run: sin cargar)")
	salida := fs.String("salida", "salida", "carpeta de los informes y del mapa (ignorada por git)")
	timeout := fs.Duration("timeout", 5*time.Minute, "deadline de toda la corrida")
	if err := fs.Parse(args); err != nil {
		return err
	}
	ctx, cancel := contexto(*timeout)
	defer cancel()

	cfg, err := config.Load[ConfigClientes]("SV_MIG")
	if err != nil {
		return err
	}
	db, err := abrirMySQL()
	if err != nil {
		return err
	}
	defer func() { _ = db.Close() }()
	d, err := legado.LeerClientes(ctx, db)
	if err != nil {
		return err
	}
	pool, err := datos.Open(ctx, cfg.PGDSN)
	if err != nil {
		return err
	}
	defer pool.Close()
	destino := &clientes.Destino{Pool: pool}
	cat, err := destino.Catalogo(ctx)
	if err != nil {
		return err
	}

	p := clientes.Planificar(d, cat)
	if err := clientes.EscribirPlan(out, p); err != nil {
		return err
	}
	ruta, err := identidad.GuardarJSON(*salida, "clientes-plan.json", p)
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
		snaps, err := snapshots.NuevoClientes(cfg.GRPC, ts, cfg.GRPCTimeout)
		if err != nil {
			return err
		}
		defer func() { _ = snaps.Cerrar() }()
		res, err := clientes.Cargar(ctx, idp, destino, snaps, p)
		if err != nil {
			return err
		}
		if err := clientes.EscribirResultado(out, res); err != nil {
			return err
		}
		if _, err := identidad.GuardarJSON(*salida, "clientes-resultado.json", res); err != nil {
			return err
		}
		if ruta, err = identidad.GuardarJSON(*salida, "clientes-mapa.json", res.Mapa); err != nil {
			return err
		}
		_, _ = fmt.Fprintf(out, "Mapa legacy → v2: %s\n", ruta)
		fallos = len(res.Fallos)
	} else {
		_, _ = fmt.Fprintln(out, "--dry-run: no se escribió nada; se verifica el estado actual.")
	}

	if *verificar {
		if err := verificarClientes(ctx, out, *salida, idp, destino, p); err != nil {
			return err
		}
	}
	if fallos > 0 {
		return fmt.Errorf("%d elementos fallaron", fallos)
	}
	return nil
}

func verificarClientes(ctx context.Context, out io.Writer, dir string, idp clientes.IdP, bd clientes.Lector, p clientes.Plan) error {
	v, err := clientes.Verificar(ctx, idp, bd, p)
	if err != nil {
		return fmt.Errorf("verificación: %w", err)
	}
	if err := clientes.EscribirVerificacion(out, v); err != nil {
		return err
	}
	if _, err := identidad.GuardarJSON(dir, "clientes-verificacion.json", v); err != nil {
		return err
	}
	if !v.OK {
		return fmt.Errorf("verificación en rojo")
	}
	return nil
}

// runClientesVaciar: borra de la BD clientes los tenants migrados (como R364).
// Sin --si solo lista.
func runClientesVaciar(args []string, out io.Writer) error {
	fs := flag.NewFlagSet("clientes-vaciar", flag.ContinueOnError)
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
	cfg, err := config.Load[ConfigClientesVaciar]("SV_MIG")
	if err != nil {
		return err
	}
	pool, err := datos.Open(ctx, cfg.PGOwnerDSN)
	if err != nil {
		return err
	}
	defer pool.Close()
	ts, err := clientes.Vaciar(ctx, pool, tid, *si)
	if werr := clientes.EscribirVaciado(out, ts, *si && err == nil); werr != nil && err == nil {
		err = werr
	}
	return err
}
