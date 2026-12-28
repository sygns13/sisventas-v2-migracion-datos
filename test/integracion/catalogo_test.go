//go:build integracion

// Integración del módulo catalogo (04-catalogo T8): MySQL de prueba
// (mysql-prueba; nunca el del host) → PostgreSQL de Catálogo en Testcontainers
// (migraciones de ../catalogo). No toca Keycloak: el tenant_id de cada empresa
// sale de un doble (la corrida contra el stack usa el IdP y el gRPC reales).
//
// Orden: (1) el usuario de solo lectura ejecuta las consultas fijas y no lee
// otra columna (1143) ni escribe; (2) preparación SINTÉTICA en la copia (ids
// 9101+): otra empresa con catálogo propio y filas excluidas por cada motivo;
// (3) plan; (4) carga; (5) reejecución sin cambios y el mismo estado de la BD;
// (6) verificación en verde; (7) RLS y auditoría; (8) lo editado en la v2
// vuelve al legado y sube la versión; (9) vaciar y recargar.
package integracion

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/go-sql-driver/mysql"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sygns13/sisventas-v2-libs-go/datos"
	"github.com/sygns13/sisventas-v2-libs-go/tenant"
	"github.com/sygns13/sisventas-v2-libs-go/testkit"

	"github.com/sygns13/sisventas-v2-migracion-datos/internal/catalogo"
	"github.com/sygns13/sisventas-v2-migracion-datos/internal/kcadmin"
	"github.com/sygns13/sisventas-v2-migracion-datos/internal/legado"
)

const preparacionCat = `
INSERT INTO empresas (id, ruc, razonsocial, activo, borrado) VALUES (9101, '20999999991', 'Sintética T8', 1, 0);
INSERT INTO tipo_productos (id, tipo, empresa_id, activo, borrado) VALUES (9101, 'GENERAL', 9101, 1, 2);
INSERT INTO marcas (id, nombre, empresa_id, activo, borrado) VALUES (9101, 'SIN MARCA', 9101, 1, 2);
INSERT INTO unidads (id, nombre, cantidad, abreviatura, empresa_id, activo, borrado) VALUES (9101, 'Unidad', 1, 'Und.', 9101, 1, 0);
INSERT INTO productos (id, nombre, tipo_producto_id, marca_id, precio_compra, codigo_unidad, codigo_producto, empresa_id, activo, borrado,
  afecto_isc, tipo_tasa_isc, tasa_isc, afecto_igv, stock_minimo) VALUES
 (9101, 'Producto 01', 9101, 9101, 1, '1234', '1234', 9101, 1, 0, 1, 2, 0.75, 2, 1.5),
 (9102, 'Sin base', 9101, 9101, 1, 'x', 'x', 9101, 1, 0, 0, 0, 0, 1, 0),
 (9103, 'IGV raro', 9101, 9101, 1, 'y', 'y', 9101, 1, 0, 0, 0, 0, 7, 0);
INSERT INTO detalle_unidad_productos (id, producto_id, unidad_id, codigo_unidad, empresa_id, activo, borrado, almacen_id) VALUES
 (9101, 9101, 9101, '1234', 9101, 1, 0, 0),
 (9103, 9103, 9101, 'y', 9101, 1, 0, 0);
`

const limpiezaCatSQL = `
DELETE FROM detalle_unidad_productos WHERE id > 9100;
DELETE FROM productos WHERE id > 9100;
DELETE FROM unidads WHERE id > 9100;
DELETE FROM marcas WHERE id > 9100;
DELETE FROM tipo_productos WHERE id > 9100;
DELETE FROM empresas WHERE id > 9100;
`

type orgsFijas map[string]uuid.UUID

func (o orgsFijas) BuscarOrganizacionPorAtributo(_ context.Context, _, valor string) (*kcadmin.Organizacion, error) {
	if t, ok := o[valor]; ok {
		return &kcadmin.Organizacion{Alias: t.String()}, nil
	}
	return nil, nil
}

// snapsCat: doble del gRPC SolicitarSnapshots de Catálogo (como snapsBD).
type snapsCat struct{ pool *pgxpool.Pool }

func (s snapsCat) Solicitar(ctx context.Context, tenants []string) (int, error) {
	for _, t := range tenants {
		tid := uuid.MustParse(t)
		if err := datos.InTenantTx(tenant.With(ctx, tid), s.pool, func(tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `INSERT INTO outbox (id, tenant_id, subject, tipo, payload) VALUES ($1, $2, $3, $4, '{}')`,
				uuid.New(), tid, "sv.catalogo.catalogo-snapshot.v1", catalogo.TipoSnapshot)
			return err
		}); err != nil {
			return 0, err
		}
	}
	return len(tenants), nil
}

// fotoCat: las tablas cargadas de un tenant, completas (con ids, versiones y
// fechas): una reejecución sin cambios no toca ni una fila.
func fotoCat(t *testing.T, ctx context.Context, pool *pgxpool.Pool, tid uuid.UUID) []string {
	t.Helper()
	var out []string
	if err := datos.InTenantTx(tenant.With(ctx, tid), pool, func(tx pgx.Tx) error {
		for _, tb := range []string{"categorias", "marcas", "presentaciones", "unidades_medida", "productos", "producto_unidades", "auditoria_catalogo"} {
			rows, err := tx.Query(ctx, "SELECT '"+tb+" ' || to_jsonb(x)::text FROM "+tb+" x ORDER BY 1")
			if err != nil {
				return err
			}
			l, err := pgx.CollectRows(rows, pgx.RowTo[string])
			if err != nil {
				return err
			}
			out = append(out, l...)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return out
}

func lecturaMySQL(t *testing.T) (lectura, admin *sql.DB) {
	t.Helper()
	dsnAdmin, dsnLectura := entorno(t, "SV_MIG_MYSQL_DSN_ADMIN"), entorno(t, "SV_MIG_MYSQL_DSN")
	if !strings.Contains(dsnAdmin, "@tcp(mysql-prueba:") || !strings.Contains(dsnLectura, "@tcp(mysql-prueba:") {
		t.Fatal("los DSN deben apuntar a mysql-prueba")
	}
	mc, err := mysql.ParseDSN(dsnLectura)
	if err != nil {
		t.Fatal(err)
	}
	mc.ParseTime = true
	return abrir(t, mc.FormatDSN()), abrir(t, dsnAdmin)
}

func TestCatalogo(t *testing.T) {
	lectura, admin := lecturaMySQL(t)
	migraciones := entorno(t, "SV_MIG_CAT_MIGRACIONES")
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Minute)
	defer cancel()

	// (1) Solo SELECT, y solo las columnas listadas.
	t.Run("usuario de solo lectura", func(t *testing.T) {
		for _, q := range []string{"SELECT p.precio_compra FROM productos p LIMIT 1",
			"SELECT d.costo_compra FROM detalle_unidad_productos d LIMIT 1", "SELECT u.user_id FROM unidads u LIMIT 1", "SELECT m.user_id FROM marcas m LIMIT 1"} {
			var x any
			if err := lectura.QueryRowContext(ctx, q).Scan(&x); err == nil || !strings.Contains(err.Error(), "1143") {
				t.Errorf("%s: err = %v (se esperaba 1143)", q, err)
			}
		}
		for _, q := range []string{"UPDATE productos SET activo = activo", "DELETE FROM unidads", "INSERT INTO marcas (id) VALUES (9999)"} {
			if _, err := lectura.ExecContext(ctx, q); err == nil {
				t.Errorf("el usuario de lectura pudo ejecutar: %s", q)
			}
		}
		if _, err := legado.LeerCatalogo(ctx, lectura); err != nil {
			t.Fatalf("las consultas fijas leen alguna columna no permitida: %v", err)
		}
	})

	// (2) Preparación sintética.
	if _, err := admin.ExecContext(ctx, limpiezaCatSQL+preparacionCat); err != nil {
		t.Fatalf("preparación: %v", err)
	}
	t.Cleanup(func() {
		lctx, c := context.WithTimeout(context.Background(), time.Minute)
		defer c()
		if _, err := admin.ExecContext(lctx, limpiezaCatSQL); err != nil {
			t.Errorf("limpieza SQL: %v", err)
		}
	})
	d, err := legado.LeerCatalogo(ctx, lectura)
	if err != nil {
		t.Fatal(err)
	}
	mapeo, err := catalogo.LeerMapeoArchivo("../../mapeos/unidades-sunat.csv")
	if err != nil {
		t.Fatal(err)
	}

	pg, err := testkit.IniciarPostgres(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = pg.Terminar(context.Background()) })
	bd := pg.BD(t)
	bd.Migrar(t, os.DirFS(migraciones))
	app, owner := testkit.Pool(t, bd.App), testkit.Pool(t, bd.Owner)
	destino := &catalogo.Destino{Pool: app}
	cat, err := destino.Catalogo(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t1, tS := uuid.Must(uuid.NewV7()), uuid.Must(uuid.NewV7())
	idp, snaps := orgsFijas{"1": t1, "9101": tS}, snapsCat{app}

	// (3) Plan. Sin la unidad sintética en el mapeo no se carga nada.
	if r, err := catalogo.Cargar(ctx, idp, destino, snaps, catalogo.Planificar(d, mapeo, cat)); err == nil || len(r.Mapa.Productos) != 0 {
		t.Fatalf("un mapeo incompleto debe bloquear: %v", err)
	}
	if f := fotoCat(t, ctx, app, t1); len(f) != 0 {
		t.Fatalf("bloqueado, pero escribió %d filas", len(f))
	}
	mapeo = append(mapeo, catalogo.UnidadMapeo{LegacyID: 9101, Nombre: "Unidad", Abreviatura: "Und.", Factor: "1",
		Accion: catalogo.AccionMigrar, CodigoSunat: "NIU", Motivo: "sintética", Revisado: true})
	plan := catalogo.Planificar(d, mapeo, cat)
	t.Run("plan", func(t *testing.T) {
		if len(plan.Bloqueos) != 0 || len(plan.Empresas) != 2 {
			t.Fatalf("bloqueos %v, empresas %d", plan.Bloqueos, len(plan.Empresas))
		}
		e := plan.Empresas[0]
		if len(e.Unidades) != 4 || len(e.Productos) != 12 || len(e.DetallesAlmacen) != 3 {
			t.Errorf("empresa 1: %d unidades, %d productos, %d solo mapa", len(e.Unidades), len(e.Productos), len(e.DetallesAlmacen))
		}
		motivos := map[string]string{}
		for _, x := range plan.Excluidos {
			motivos[fmt.Sprintf("%s %d", x.Tabla, x.LegacyID)] = x.Motivo
		}
		// Paquete X3 (detalles 7, 9 y 10) no se migra (R358).
		for k, m := range map[string]string{
			"detalle_unidad_productos 7": catalogo.MotivoUnidadNoMigrada, "detalle_unidad_productos 9": catalogo.MotivoUnidadNoMigrada,
			"detalle_unidad_productos 10": catalogo.MotivoUnidadNoMigrada, "detalle_unidad_productos 12": catalogo.MotivoProductoNoMigrado,
			"detalle_unidad_productos 16": catalogo.MotivoBorrado, "detalle_unidad_productos 9103": catalogo.MotivoProductoNoMigrado,
			"productos 9102": catalogo.MotivoSinBase, "productos 9103": catalogo.MotivoAfectacion,
		} {
			if motivos[k] != m {
				t.Errorf("%s: %q, quiero %q", k, motivos[k], m)
			}
		}
	})

	// (4) Carga.
	r1, err := catalogo.Cargar(ctx, idp, destino, snaps, plan)
	if err != nil || len(r1.Fallos) != 0 {
		t.Fatalf("carga: %v %+v", err, r1.Fallos)
	}
	if r1.BD.ProductosCreados != 13 || r1.BD.UnidadesCreadas != 5 || r1.SnapshotsEncolados != 2 || r1.BD.ProductosActualizados != 0 {
		t.Errorf("primera carga = %+v", r1)
	}
	foto := slices.Concat(fotoCat(t, ctx, app, t1), fotoCat(t, ctx, app, tS))

	// (5) Reejecución idéntica: ni una fila cambia y el mapa es el mismo.
	r2, err := catalogo.Cargar(ctx, idp, destino, snaps, plan)
	if err != nil || len(r2.Fallos) != 0 || r2.BD.Total() != 0 {
		t.Fatalf("reejecución: %v %+v", err, r2)
	}
	if !slices.Equal(foto, slices.Concat(fotoCat(t, ctx, app, t1), fotoCat(t, ctx, app, tS))) {
		t.Error("la reejecución cambió la BD")
	}
	if !slices.Equal(r1.Mapa.Productos, r2.Mapa.Productos) || !slices.Equal(r1.Mapa.ProductoUnidades, r2.Mapa.ProductoUnidades) {
		t.Error("la reejecución cambió el mapa")
	}

	// (6) Verificación.
	verde := func(t *testing.T) {
		t.Helper()
		v, err := catalogo.Verificar(ctx, idp, destino, plan)
		if err != nil {
			t.Fatal(err)
		}
		for _, c := range v.Chequeos {
			if !c.OK {
				t.Errorf("en rojo: %s %v", c.Nombre, c.Detalle)
			}
		}
	}
	verde(t)

	enTenant := func(tid uuid.UUID, sql string, dest []any, args ...any) error {
		return datos.InTenantTx(tenant.With(ctx, tid), app, func(tx pgx.Tx) error {
			if len(dest) == 0 {
				_, err := tx.Exec(ctx, sql, args...)
				return err
			}
			return tx.QueryRow(ctx, sql, args...).Scan(dest...)
		})
	}

	// (7) RLS: el tenant sintético solo ve lo suyo, con el mismo código que la empresa 1; auditoría.
	t.Run("RLS y auditoría", func(t *testing.T) {
		var productos, ajenos, auditados int
		var afectacion, sistema, monto, stock string
		if err := enTenant(tS, `SELECT count(*), count(*) FILTER (WHERE tenant_id <> $1), min(afectacion_igv), min(isc_sistema),
       min(trim_scale(isc_monto))::text, min(trim_scale(stock_minimo))::text FROM productos`,
			[]any{&productos, &ajenos, &afectacion, &sistema, &monto, &stock}, tS); err != nil {
			t.Fatal(err)
		}
		if productos != 1 || ajenos != 0 || afectacion != "20" || sistema != "02" || monto != "0.75" || stock != "1.5" {
			t.Errorf("tenant sintético: %d productos (%d ajenos), IGV %s, ISC %s %s, stock %s", productos, ajenos, afectacion, sistema, monto, stock)
		}
		if err := enTenant(tS, `SELECT count(*) FROM auditoria_catalogo WHERE actor = $1 AND accion = 'CREAR'`, []any{&auditados}, catalogo.ActorMigracion); err != nil || auditados != 3 {
			t.Errorf("auditoría: %d (%v); quiero 3: categoría, unidad y producto", auditados, err)
		}
	})

	// (8) Lo editado en la v2 vuelve al legado; lo que el legado no tiene (icbper) se conserva.
	t.Run("reejecución sobre datos editados", func(t *testing.T) {
		for _, q := range []string{
			`UPDATE unidades_medida SET codigo_sunat = 'NIU', version = version + 1 WHERE legacy_id = 4`,
			// Sistema 03 con precio sugerido (04 T10): el legado no lo tiene y la BD solo lo admite en el 03.
			`UPDATE productos SET nombre = 'Editado', icbper = true, isc_sistema = '03', isc_tasa = 10, isc_monto = NULL,
       isc_precio_sugerido = 4.5, version = version + 1 WHERE legacy_id = 9`,
			// La base del producto 18 pasa a otra unidad migrada; la del 1, a una creada en la v2.
			`UPDATE producto_unidades SET es_base = false WHERE legacy_id IN (14, 5)`,
			`UPDATE producto_unidades SET es_base = true, factor = 1 WHERE legacy_id = 21`,
			`INSERT INTO producto_unidades (id, tenant_id, producto_id, unidad_medida_id, factor, es_base)
SELECT gen_random_uuid(), p.tenant_id, p.id, m.id, 1, true FROM productos p, unidades_medida m WHERE p.legacy_id = 1 AND m.legacy_id = 7`,
			// Producto creado en la v2 que usa la unidad 4 (R328).
			`WITH n AS (INSERT INTO productos (id, tenant_id, codigo, nombre, categoria_id, afectacion_igv)
  SELECT gen_random_uuid(), tenant_id, 'nuevo-v2', 'Nuevo v2', id, '10' FROM categorias WHERE legacy_id = 1 RETURNING id, tenant_id)
INSERT INTO producto_unidades (id, tenant_id, producto_id, unidad_medida_id, factor, es_base)
SELECT gen_random_uuid(), n.tenant_id, n.id, m.id, 1, true FROM n, unidades_medida m WHERE m.legacy_id = 4`,
		} {
			if err := enTenant(t1, q, nil); err != nil {
				t.Fatalf("%s: %v", q, err)
			}
		}
		if v, err := catalogo.Verificar(ctx, idp, destino, plan); err != nil || v.OK {
			t.Fatalf("la verificación debe detectar lo editado: %v %v", err, v.OK)
		}
		r, err := catalogo.Cargar(ctx, idp, destino, snaps, plan)
		if err != nil || len(r.Fallos) != 0 {
			t.Fatalf("reejecución: %v %+v", err, r)
		}
		// Productos: 9 (editado), 18 y 1 (unidades) y el de la v2.
		if r.BD.UnidadesActualizadas != 1 || r.BD.ProductosActualizados != 4 || r.BD.ProductosCreados != 0 || r.BD.UnidadesVentaCreadas != 0 {
			t.Errorf("cambios = %+v", r.BD)
		}
		var icbper bool
		var version, nueva, bases int
		if err := enTenant(t1, `SELECT icbper, version, (SELECT version FROM productos WHERE codigo = 'nuevo-v2'),
       (SELECT count(*) FROM producto_unidades WHERE es_base) FROM productos WHERE legacy_id = 9`, []any{&icbper, &version, &nueva, &bases}); err != nil {
			t.Fatal(err)
		}
		if !icbper || version != 3 || nueva != 2 || bases != 13 {
			t.Errorf("icbper %v, versión del 9 %d, versión del nuevo %d, bases %d", icbper, version, nueva, bases)
		}
		verde(t)
		if r, err := catalogo.Cargar(ctx, idp, destino, snaps, plan); err != nil || r.BD.Total() != 0 {
			t.Errorf("la siguiente corrida no debe cambiar nada: %v %+v", err, r.BD)
		}
	})

	// (9) catalogo-vaciar (rol _owner): sin --si no borra; no toca un tenant sin filas migradas.
	t.Run("vaciar y recargar", func(t *testing.T) {
		ajeno := uuid.Must(uuid.NewV7())
		if err := enTenant(ajeno, `INSERT INTO categorias (id, tenant_id, nombre) VALUES (gen_random_uuid(), $1, 'Propia')`, nil, ajeno); err != nil {
			t.Fatal(err)
		}
		if ts, err := catalogo.Vaciar(ctx, owner, uuid.Nil, false); err != nil || len(ts) != 2 || ts[0].Filas != 0 {
			t.Fatalf("listar: %v %+v", err, ts)
		}
		if ts, err := catalogo.Vaciar(ctx, owner, tS, true); err != nil || len(ts) != 1 || ts[0].Filas == 0 {
			t.Fatalf("vaciar uno: %v %+v", err, ts)
		}
		if n := len(fotoCat(t, ctx, app, t1)); n == 0 {
			t.Error("--tenant vació también la empresa 1")
		}
		if _, err := catalogo.Vaciar(ctx, owner, uuid.Nil, true); err != nil {
			t.Fatal(err)
		}
		if a, b, c := len(fotoCat(t, ctx, app, t1)), len(fotoCat(t, ctx, app, tS)), len(fotoCat(t, ctx, app, ajeno)); a != 0 || b != 0 || c != 1 {
			t.Errorf("tras vaciar: empresa 1 %d, sintética %d, ajeno %d filas", a, b, c)
		}
		if r, err := catalogo.Cargar(ctx, idp, destino, snaps, plan); err != nil || len(r.Fallos) != 0 || r.BD.ProductosCreados != 13 {
			t.Fatalf("recarga: %v %+v", err, r)
		}
		verde(t)
	})
}
