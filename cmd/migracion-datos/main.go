// CLI de la migración de datos del legado a la v2 (ADR-017). Solo local (R18).
//
//	migracion-datos identidad [--dry-run] [--salida DIR] [--timeout 5m]
//	migracion-datos organizacion [--dry-run] [--verificar] [--salida DIR] [--timeout 5m]
//	migracion-datos catalogo [--dry-run] [--verificar] [--mapeo CSV] [--salida DIR] [--timeout 5m]
//	migracion-datos clientes [--dry-run] [--verificar] [--salida DIR] [--timeout 5m]
//	migracion-datos precios [--dry-run] [--verificar] [--mapeo CSV] [--salida DIR] [--timeout 5m]
//	migracion-datos inventario [--dry-run] [--verificar] [--mapeo CSV] [--salida DIR] [--timeout 5m]
//
// identidad (02-identidad T7, H-IDN-08): lee users/datos_users/empresas del
// MySQL legado (consultas fijas, sin credenciales) y crea en el IdP las
// organizaciones (alias = tenant_id), los grupos rol-* y los usuarios con
// legacy_user_id. --dry-run solo informa (no se conecta al IdP).
//
// organizacion (03-organizacion T10, design §8): lee empresas, almacens,
// configs, datos_users, users.almacen_id, tipo_documentos, la geografía y la
// primera venta; carga la BD de Organización (rol de la app, RLS, upsert por
// legacy_id), asegura la organización y sus grupos rol-* en el IdP y pide un
// OrganizacionSnapshot por tenant (gRPC). Requiere identidad antes.
// --dry-run solo informa (lee el catálogo de la BD); --verificar compara la
// BD y el IdP con el plan al final (con --dry-run, sin cargar).
//
// catalogo (04-catalogo T8, design §8): lee tipo_productos, marcas,
// presentacions, unidads, productos y detalle_unidad_productos (sin precios ni
// costos: 06 y 07) y el mapeo revisado de unidades SUNAT; carga la BD de
// Catálogo y pide un CatalogoSnapshot por tenant. Requiere organizacion antes.
// Mismas opciones que organizacion.
//
// clientes (05-clientes T8, design §7): lee clientes y tipo_documentos; carga
// la BD de Clientes (con "Clientes varios" en cada tenant) y pide un
// ClientesSnapshot por tenant. Requiere organizacion antes. Mismas opciones.
//
// precios (06-precios-promociones T9, design §8): lee los precios de productos
// y detalle_unidad_productos y las ventas emitidas; carga la lista "General" y
// las de cada almacén en la BD de Precios y pide un PreciosSnapshot por tenant.
// Requiere organizacion y catalogo antes. Mismas opciones que catalogo;
// --verificar además cotiza cada precio y las últimas ventas (gRPC Cotizar).
//
// inventario (07-inventario T9, design §8): lee stocks, lotes, retiros y
// costos; carga existencias, lotes, kardex y costos en la BD de Inventario,
// pone ACTIVO el tenant y pide un InventarioSnapshot por tenant. Requiere
// organizacion y catalogo antes. Mismas opciones que catalogo. El kardex es
// inmutable: una recarga con diferencias exige inventario-vaciar.
//
// Configuración (entorno):
//
//	SV_MIG_MYSQL_DSN        DSN de go-sql-driver/mysql (usuario de solo lectura)
//	SV_MIG_IDP_ADMIN_URL    p. ej. http://keycloak:8080/admin/realms/sisventas
//	SV_MIG_CLAVE_PRUEBA     contraseña fija de los usuarios de prueba (≥ 10, R148)
//	SV_IDP_TOKEN_URL, SV_IDP_CLIENT_ID, SV_IDP_CLIENT_SECRET   cuenta svc-migracion
//	SV_MIG_PG_DSN           organizacion: DSN del rol organizacion_app
//	SV_MIG_ORG_GRPC         organizacion: gRPC interno (p. ej. organizacion:9090)
//	SV_MIG_CAT_PG_DSN       catalogo: DSN del rol catalogo_app
//	SV_MIG_CAT_GRPC         catalogo: gRPC interno (p. ej. catalogo:9090)
//	SV_MIG_CLI_PG_DSN       clientes: DSN del rol clientes_app
//	SV_MIG_CLI_GRPC         clientes: gRPC interno (p. ej. clientes:9090)
//	SV_MIG_PRE_PG_DSN       precios: DSN del rol precios_app (además usa SV_MIG_PG_DSN y SV_MIG_CAT_PG_DSN)
//	SV_MIG_PRE_GRPC         precios: gRPC interno (p. ej. precios:9090)
//	SV_MIG_INV_PG_DSN       inventario: DSN del rol inventario_app (además usa SV_MIG_PG_DSN y SV_MIG_CAT_PG_DSN)
//	SV_MIG_INV_GRPC         inventario: gRPC interno (p. ej. inventario:9090)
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

	"github.com/go-sql-driver/mysql"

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

// ConfigOrganizacion: destino del módulo organizacion.
type ConfigOrganizacion struct {
	PGDSN       string        `env:"PG_DSN" required:"true"`
	GRPC        string        `env:"ORG_GRPC" default:"organizacion:9090"`
	GRPCTimeout time.Duration `env:"ORG_GRPC_TIMEOUT" default:"30s"`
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
	_, _ = fmt.Fprintln(w, "     migracion-datos organizacion [--dry-run] [--verificar] [--salida DIR] [--timeout 5m]")
	_, _ = fmt.Fprintln(w, "     migracion-datos organizacion-vaciar [--si] [--empresa ID] [--timeout 1m]")
	_, _ = fmt.Fprintln(w, "     migracion-datos catalogo [--dry-run] [--verificar] [--mapeo CSV] [--salida DIR] [--timeout 5m]")
	_, _ = fmt.Fprintln(w, "     migracion-datos catalogo-vaciar [--si] [--tenant UUID] [--timeout 1m]")
	_, _ = fmt.Fprintln(w, "     migracion-datos clientes [--dry-run] [--verificar] [--salida DIR] [--timeout 5m]")
	_, _ = fmt.Fprintln(w, "     migracion-datos clientes-vaciar [--si] [--tenant UUID] [--timeout 1m]")
	_, _ = fmt.Fprintln(w, "     migracion-datos precios [--dry-run] [--verificar] [--mapeo CSV] [--salida DIR] [--timeout 5m]")
	_, _ = fmt.Fprintln(w, "     migracion-datos precios-vaciar [--si] [--tenant UUID] [--timeout 1m]")
	_, _ = fmt.Fprintln(w, "     migracion-datos inventario [--dry-run] [--verificar] [--mapeo CSV] [--salida DIR] [--timeout 5m]")
	_, _ = fmt.Fprintln(w, "     migracion-datos inventario-vaciar [--si] [--tenant UUID] [--timeout 1m]")
}

func run(args []string, out io.Writer) error {
	if len(args) == 0 {
		uso(os.Stderr)
		return errors.New("módulo faltante")
	}
	switch args[0] {
	case "identidad":
		return runIdentidad(args[1:], out)
	case "organizacion":
		return runOrganizacion(args[1:], out)
	case "organizacion-vaciar":
		return runVaciar(args[1:], out)
	case "catalogo":
		return runCatalogo(args[1:], out)
	case "catalogo-vaciar":
		return runCatalogoVaciar(args[1:], out)
	case "clientes":
		return runClientes(args[1:], out)
	case "clientes-vaciar":
		return runClientesVaciar(args[1:], out)
	case "precios":
		return runPrecios(args[1:], out)
	case "precios-vaciar":
		return runPreciosVaciar(args[1:], out)
	case "inventario":
		return runInventario(args[1:], out)
	case "inventario-vaciar":
		return runInventarioVaciar(args[1:], out)
	}
	uso(os.Stderr)
	return errors.New("módulo desconocido")
}

func contexto(timeout time.Duration) (context.Context, context.CancelFunc) {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	ctx, cancel := context.WithTimeout(ctx, timeout)
	return ctx, func() { cancel(); stop() }
}

func runIdentidad(args []string, out io.Writer) error {
	fs := flag.NewFlagSet("identidad", flag.ContinueOnError)
	seco := fs.Bool("dry-run", false, "solo informa; no escribe en el IdP")
	salida := fs.String("salida", "salida", "carpeta del informe y del mapa (ignorada por git)")
	timeout := fs.Duration("timeout", 5*time.Minute, "deadline de toda la corrida")
	if err := fs.Parse(args); err != nil {
		return err
	}
	ctx, cancel := contexto(*timeout)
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
	db, err := abrirMySQL()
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

// abrirMySQL: el origen legado, con parseTime (fechas de configs y ventas).
func abrirMySQL() (*sql.DB, error) {
	cfg, err := config.Load[ConfigMySQL]("SV_MIG")
	if err != nil {
		return nil, err
	}
	mc, err := mysql.ParseDSN(cfg.DSN)
	if err != nil {
		return nil, fmt.Errorf("SV_MIG_MYSQL_DSN: %w", err)
	}
	mc.ParseTime = true
	return sql.Open("mysql", mc.FormatDSN())
}

func cargar(ctx context.Context, p identidad.Plan) (identidad.Resultado, error) {
	cli, cfg, _, err := clienteIdP()
	if err != nil {
		return identidad.Resultado{}, err
	}
	return identidad.Cargar(ctx, cli, p, identidad.Opciones{ClavePrueba: cfg.ClavePrueba})
}

// clienteIdP: Admin API con el token de svc-migracion.
func clienteIdP() (*kcadmin.Cliente, ConfigIdP, *auth.TokenSource, error) {
	cfg, err := config.Load[ConfigIdP]("SV_MIG")
	if err != nil {
		return nil, cfg, nil, err
	}
	cfgSvc, err := config.Load[auth.ConfigServicio]("SV_IDP")
	if err != nil {
		return nil, cfg, nil, err
	}
	ts, err := auth.NuevoTokenSource(cfgSvc)
	if err != nil {
		return nil, cfg, nil, err
	}
	cli := httpx.NewClient(cfg.Timeout)
	cli.Transport = auth.Transport(ts, cli.Transport)
	return kcadmin.Nuevo(cfg.AdminURL, cli), cfg, ts, nil
}
