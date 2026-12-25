package main

import (
	"flag"
	"fmt"
	"io"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sygns13/sisventas-v2-libs-go/config"
	"github.com/sygns13/sisventas-v2-libs-go/datos"

	"github.com/sygns13/sisventas-v2-migracion-datos/internal/catalogo"
	"github.com/sygns13/sisventas-v2-migracion-datos/internal/identidad"
	"github.com/sygns13/sisventas-v2-migracion-datos/internal/legado"
	"github.com/sygns13/sisventas-v2-migracion-datos/internal/precios"
	"github.com/sygns13/sisventas-v2-migracion-datos/internal/snapshots"
)

// ConfigPrecios: destino del módulo precios y las BD de las que toma los ids
// (Organización y Catálogo, con el rol de su app; solo SELECT).
type ConfigPrecios struct {
	OrgPGDSN    string        `env:"PG_DSN" required:"true"`
	CatPGDSN    string        `env:"CAT_PG_DSN" required:"true"`
	PGDSN       string        `env:"PRE_PG_DSN" required:"true"`
	GRPC        string        `env:"PRE_GRPC" default:"precios:9090"`
	GRPCTimeout time.Duration `env:"PRE_GRPC_TIMEOUT" default:"30s"`
}

// ConfigPreciosVaciar: BD precios con el rol _owner (solo precios-vaciar).
type ConfigPreciosVaciar struct {
	PGOwnerDSN string `env:"PRE_PG_OWNER_DSN" required:"true"`
}

// runPrecios: módulo precios (06-precios-promociones T9).
func runPrecios(args []string, out io.Writer) error {
	fs := flag.NewFlagSet("precios", flag.ContinueOnError)
	seco := fs.Bool("dry-run", false, "solo informa; no escribe en la BD")
	verificar := fs.Bool("verificar", false, "al final, compara la BD con el plan y cotiza precios y ventas (con --dry-run: sin cargar)")
	mapeo := fs.String("mapeo", "mapeos/unidades-sunat.csv", "mapeo de unidades SUNAT revisado")
	salida := fs.String("salida", "salida", "carpeta de los informes y del mapa (ignorada por git)")
	timeout := fs.Duration("timeout", 5*time.Minute, "deadline de toda la corrida")
	if err := fs.Parse(args); err != nil {
		return err
	}
	ctx, cancel := contexto(*timeout)
	defer cancel()

	cfg, err := config.Load[ConfigPrecios]("SV_MIG")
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
	d, err := legado.LeerPrecios(ctx, db)
	if err != nil {
		return err
	}
	pools := map[string]*pgxpool.Pool{}
	for _, dsn := range []string{cfg.OrgPGDSN, cfg.CatPGDSN, cfg.PGDSN} {
		pool, err := datos.Open(ctx, dsn)
		if err != nil {
			return err
		}
		defer pool.Close()
		pools[dsn] = pool
	}
	origen := &precios.Origen{Organizacion: pools[cfg.OrgPGDSN], Catalogo: pools[cfg.CatPGDSN]}
	destino := &precios.Destino{Pool: pools[cfg.PGDSN]}
	cat, err := (&catalogo.Destino{Pool: origen.Catalogo}).Catalogo(ctx)
	if err != nil {
		return err
	}

	p := precios.Planificar(d, catalogo.Planificar(d.Catalogo, unidades, cat), time.Now())
	if err := precios.EscribirPlan(out, p); err != nil {
		return err
	}
	ruta, err := identidad.GuardarJSON(*salida, "precios-plan.json", p)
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
	motor, err := snapshots.NuevoPrecios(cfg.GRPC, ts, cfg.GRPCTimeout)
	if err != nil {
		return err
	}
	defer func() { _ = motor.Cerrar() }()
	var fallos int
	if !*seco {
		res, err := precios.Cargar(ctx, idp, origen, destino, motor, p)
		if err != nil {
			return err
		}
		if err := precios.EscribirResultado(out, res); err != nil {
			return err
		}
		if _, err := identidad.GuardarJSON(*salida, "precios-resultado.json", res); err != nil {
			return err
		}
		if ruta, err = identidad.GuardarJSON(*salida, "precios-mapa.json", res.Mapa); err != nil {
			return err
		}
		_, _ = fmt.Fprintf(out, "Mapa legacy → v2: %s\n", ruta)
		fallos = len(res.Fallos)
	} else {
		_, _ = fmt.Fprintln(out, "--dry-run: no se escribió nada; se verifica el estado actual.")
	}

	if *verificar {
		if err := verificarPrecios(out, *salida, func() (precios.Verificacion, error) {
			return precios.Verificar(ctx, idp, origen, destino, motor, p)
		}); err != nil {
			return err
		}
	}
	if fallos > 0 {
		return fmt.Errorf("%d elementos fallaron", fallos)
	}
	return nil
}

func verificarPrecios(out io.Writer, dir string, verificar func() (precios.Verificacion, error)) error {
	v, err := verificar()
	if err != nil {
		return fmt.Errorf("verificación: %w", err)
	}
	if err := precios.EscribirVerificacion(out, v); err != nil {
		return err
	}
	if _, err := identidad.GuardarJSON(dir, "precios-verificacion.json", v); err != nil {
		return err
	}
	if !v.OK {
		return fmt.Errorf("verificación en rojo")
	}
	return nil
}

// runPreciosVaciar: borra de la BD precios los tenants migrados (R499).
// Sin --si solo lista.
func runPreciosVaciar(args []string, out io.Writer) error {
	fs := flag.NewFlagSet("precios-vaciar", flag.ContinueOnError)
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
	cfg, err := config.Load[ConfigPreciosVaciar]("SV_MIG")
	if err != nil {
		return err
	}
	pool, err := datos.Open(ctx, cfg.PGOwnerDSN)
	if err != nil {
		return err
	}
	defer pool.Close()
	ts, err := precios.Vaciar(ctx, pool, tid, *si)
	if werr := precios.EscribirVaciado(out, ts, *si && err == nil); werr != nil && err == nil {
		err = werr
	}
	return err
}
