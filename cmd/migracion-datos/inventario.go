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
	"github.com/sygns13/sisventas-v2-migracion-datos/internal/inventario"
	"github.com/sygns13/sisventas-v2-migracion-datos/internal/legado"
	"github.com/sygns13/sisventas-v2-migracion-datos/internal/snapshots"
)

// ConfigInventario: destino del módulo inventario y las BD de las que toma los ids
// (Organización y Catálogo, con el rol de su app; solo SELECT).
type ConfigInventario struct {
	OrgPGDSN    string        `env:"PG_DSN" required:"true"`
	CatPGDSN    string        `env:"CAT_PG_DSN" required:"true"`
	PGDSN       string        `env:"INV_PG_DSN" required:"true"`
	GRPC        string        `env:"INV_GRPC" default:"inventario:9090"`
	GRPCTimeout time.Duration `env:"INV_GRPC_TIMEOUT" default:"30s"`
}

// ConfigInventarioVaciar: BD inventario con el rol _owner (solo inventario-vaciar).
type ConfigInventarioVaciar struct {
	PGOwnerDSN string `env:"INV_PG_OWNER_DSN" required:"true"`
}

// runInventario: módulo inventario (07-inventario T9).
func runInventario(args []string, out io.Writer) error {
	fs := flag.NewFlagSet("inventario", flag.ContinueOnError)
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

	cfg, err := config.Load[ConfigInventario]("SV_MIG")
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
	d, err := legado.LeerInventario(ctx, db)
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
	origen := &inventario.Origen{Organizacion: pools[cfg.OrgPGDSN], Catalogo: pools[cfg.CatPGDSN]}
	destino := &inventario.Destino{Pool: pools[cfg.PGDSN]}
	cat, err := (&catalogo.Destino{Pool: origen.Catalogo}).Catalogo(ctx)
	if err != nil {
		return err
	}

	p := inventario.Planificar(d, catalogo.Planificar(d.Catalogo, unidades, cat))
	if err := inventario.EscribirPlan(out, p); err != nil {
		return err
	}
	ruta, err := identidad.GuardarJSON(*salida, "inventario-plan.json", p)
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
	snaps, err := snapshots.NuevoInventario(cfg.GRPC, ts, cfg.GRPCTimeout)
	if err != nil {
		return err
	}
	defer func() { _ = snaps.Cerrar() }()
	var fallos int
	if !*seco {
		res, err := inventario.Cargar(ctx, idp, origen, destino, snaps, p)
		if err != nil {
			return err
		}
		if err := inventario.EscribirResultado(out, res); err != nil {
			return err
		}
		if _, err := identidad.GuardarJSON(*salida, "inventario-resultado.json", res); err != nil {
			return err
		}
		if ruta, err = identidad.GuardarJSON(*salida, "inventario-mapa.json", res.Mapa); err != nil {
			return err
		}
		_, _ = fmt.Fprintf(out, "Mapa legacy → v2: %s\n", ruta)
		fallos = len(res.Fallos)
	} else {
		_, _ = fmt.Fprintln(out, "--dry-run: no se escribió nada; se verifica el estado actual.")
	}

	if *verificar {
		if err := verificarInventario(out, *salida, func() (inventario.Verificacion, error) {
			return inventario.Verificar(ctx, idp, origen, destino, p)
		}); err != nil {
			return err
		}
	}
	if fallos > 0 {
		return fmt.Errorf("%d elementos fallaron", fallos)
	}
	return nil
}

func verificarInventario(out io.Writer, dir string, verificar func() (inventario.Verificacion, error)) error {
	v, err := verificar()
	if err != nil {
		return fmt.Errorf("verificación: %w", err)
	}
	if err := inventario.EscribirVerificacion(out, v); err != nil {
		return err
	}
	if _, err := identidad.GuardarJSON(dir, "inventario-verificacion.json", v); err != nil {
		return err
	}
	if !v.OK {
		return fmt.Errorf("verificación en rojo")
	}
	return nil
}

// runInventarioVaciar: borra de la BD inventario los tenants migrados.
// Sin --si solo lista.
func runInventarioVaciar(args []string, out io.Writer) error {
	fs := flag.NewFlagSet("inventario-vaciar", flag.ContinueOnError)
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
	cfg, err := config.Load[ConfigInventarioVaciar]("SV_MIG")
	if err != nil {
		return err
	}
	pool, err := datos.Open(ctx, cfg.PGOwnerDSN)
	if err != nil {
		return err
	}
	defer pool.Close()
	ts, err := inventario.Vaciar(ctx, pool, tid, *si)
	if werr := inventario.EscribirVaciado(out, ts, *si && err == nil); werr != nil && err == nil {
		err = werr
	}
	return err
}
