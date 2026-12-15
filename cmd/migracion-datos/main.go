// CLI de la migración de datos del legado a la v2 (ADR-017). Solo local (R18).
//
//	migracion-datos identidad [--dry-run] [--salida DIR] [--timeout 5m]
//
// identidad (02-identidad T7, H-IDN-08): lee users/datos_users/empresas del
// MySQL legado (consultas fijas, sin credenciales) y crea en el IdP las
// organizaciones (alias = tenant_id), los grupos rol-* y los usuarios con
// legacy_user_id. --dry-run solo informa (no se conecta al IdP).
//
// Configuración (entorno):
//
//	SV_MIG_MYSQL_DSN        DSN de go-sql-driver/mysql (usuario de solo lectura)
//	SV_MIG_IDP_ADMIN_URL    p. ej. http://keycloak:8080/admin/realms/sisventas
//	SV_MIG_CLAVE_PRUEBA     contraseña fija de los usuarios de prueba (≥ 10, R148)
//	SV_IDP_TOKEN_URL, SV_IDP_CLIENT_ID, SV_IDP_CLIENT_SECRET   cuenta svc-migracion
package main

import (
	"context"
	"database/sql"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"syscall"
	"time"

	_ "github.com/go-sql-driver/mysql"

	"github.com/sygns13/sisventas-v2-libs-go/auth"
	"github.com/sygns13/sisventas-v2-libs-go/config"
	"github.com/sygns13/sisventas-v2-libs-go/httpx"
	"github.com/sygns13/sisventas-v2-libs-go/obs"

	"github.com/sygns13/sisventas-v2-migracion-datos/internal/identidad"
	"github.com/sygns13/sisventas-v2-migracion-datos/internal/kcadmin"
	"github.com/sygns13/sisventas-v2-migracion-datos/internal/legado"
)

// ConfigMySQL: origen legado.
type ConfigMySQL struct {
	DSN string `env:"MYSQL_DSN" required:"true"`
}

// ConfigIdP: destino (solo en la carga real).
type ConfigIdP struct {
	AdminURL    string        `env:"IDP_ADMIN_URL" required:"true"`
	ClavePrueba string        `env:"CLAVE_PRUEBA" required:"true"`
	Timeout     time.Duration `env:"IDP_TIMEOUT" default:"15s"`
}

func main() {
	slog.SetDefault(obs.NewJSONLogger(os.Stderr, slog.LevelInfo))
	if err := run(os.Args[1:], os.Stdout); err != nil {
		slog.Error("migracion-datos terminó con error", slog.Any("error", err))
		os.Exit(1)
	}
}

func uso(w io.Writer) {
	_, _ = fmt.Fprintln(w, "uso: migracion-datos identidad [--dry-run] [--salida DIR] [--timeout 5m]")
}

func run(args []string, out io.Writer) error {
	if len(args) == 0 || args[0] != "identidad" {
		uso(os.Stderr)
		return errors.New("módulo desconocido o faltante")
	}
	fs := flag.NewFlagSet("identidad", flag.ContinueOnError)
	seco := fs.Bool("dry-run", false, "solo informa; no escribe en el IdP")
	salida := fs.String("salida", "salida", "carpeta del informe y del mapa (ignorada por git)")
	timeout := fs.Duration("timeout", 5*time.Minute, "deadline de toda la corrida")
	if err := fs.Parse(args[1:]); err != nil {
		return err
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	ctx, cancel := context.WithTimeout(ctx, *timeout)
	defer cancel()

	p, err := planificar(ctx)
	if err != nil {
		return err
	}
	if err := identidad.EscribirPlan(out, p); err != nil {
		return err
	}
	ruta, err := identidad.GuardarJSON(*salida, "identidad-plan.json", p)
	if err != nil {
		return err
	}
	_, _ = fmt.Fprintf(out, "\nPlan: %s\n", ruta)
	if *seco {
		_, _ = fmt.Fprintln(out, "--dry-run: no se escribió nada en el IdP.")
		return nil
	}

	res, err := cargar(ctx, p)
	if e := identidad.EscribirResultado(out, res); e != nil && err == nil {
		err = e
	}
	if len(res.Mapa.Usuarios) > 0 || len(res.Mapa.Empresas) > 0 {
		if ruta, e := identidad.GuardarJSON(*salida, "identidad-mapa.json", res.Mapa); e == nil {
			_, _ = fmt.Fprintf(out, "Mapa legacy → v2: %s\n", ruta)
		} else if err == nil {
			err = e
		}
	}
	if _, e := identidad.GuardarJSON(*salida, "identidad-resultado.json", res); e != nil && err == nil {
		err = e
	}
	if err == nil && len(res.Fallos) > 0 {
		err = fmt.Errorf("%d elementos fallaron", len(res.Fallos))
	}
	return err
}

func planificar(ctx context.Context) (identidad.Plan, error) {
	cfg, err := config.Load[ConfigMySQL]("SV_MIG")
	if err != nil {
		return identidad.Plan{}, err
	}
	db, err := sql.Open("mysql", cfg.DSN)
	if err != nil {
		return identidad.Plan{}, err
	}
	defer func() { _ = db.Close() }()
	d, err := legado.Leer(ctx, db)
	if err != nil {
		return identidad.Plan{}, err
	}
	return identidad.Planificar(d), nil
}

func cargar(ctx context.Context, p identidad.Plan) (identidad.Resultado, error) {
	cfg, err := config.Load[ConfigIdP]("SV_MIG")
	if err != nil {
		return identidad.Resultado{}, err
	}
	cfgSvc, err := config.Load[auth.ConfigServicio]("SV_IDP")
	if err != nil {
		return identidad.Resultado{}, err
	}
	ts, err := auth.NuevoTokenSource(cfgSvc)
	if err != nil {
		return identidad.Resultado{}, err
	}
	cli := httpx.NewClient(cfg.Timeout)
	cli.Transport = auth.Transport(ts, cli.Transport)
	return identidad.Cargar(ctx, kcadmin.Nuevo(cfg.AdminURL, cli), p, identidad.Opciones{ClavePrueba: cfg.ClavePrueba})
}
