package main

import (
	"flag"
	"io"
	"time"

	"github.com/sygns13/sisventas-v2-libs-go/config"
	"github.com/sygns13/sisventas-v2-libs-go/datos"

	"github.com/sygns13/sisventas-v2-migracion-datos/internal/organizacion"
)

// ConfigVaciar: BD organizacion con el rol _owner (solo para organizacion-vaciar).
type ConfigVaciar struct {
	PGOwnerDSN string `env:"PG_OWNER_DSN" required:"true"`
}

// runVaciar: borra de la BD organizacion las empresas migradas (p. ej. tras task test:integracion, que cambia los
// tenant_id del IdP). Sin --si solo lista.
func runVaciar(args []string, out io.Writer) error {
	fs := flag.NewFlagSet("organizacion-vaciar", flag.ContinueOnError)
	si := fs.Bool("si", false, "borra de verdad (sin él solo lista)")
	empresa := fs.Int64("empresa", 0, "solo la empresa con este id legado (0 = todas las migradas)")
	timeout := fs.Duration("timeout", time.Minute, "deadline de toda la corrida")
	if err := fs.Parse(args); err != nil {
		return err
	}
	ctx, cancel := contexto(*timeout)
	defer cancel()
	cfg, err := config.Load[ConfigVaciar]("SV_MIG")
	if err != nil {
		return err
	}
	pool, err := datos.Open(ctx, cfg.PGOwnerDSN)
	if err != nil {
		return err
	}
	defer pool.Close()
	es, err := organizacion.Vaciar(ctx, pool, *empresa, *si)
	if werr := organizacion.EscribirVaciado(out, es, *si && err == nil); werr != nil && err == nil {
		err = werr
	}
	return err
}
