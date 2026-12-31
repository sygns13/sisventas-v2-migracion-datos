//go:build integracion

// Integración del módulo inventario (07-inventario T9): MySQL de prueba
// (mysql-prueba; nunca el del host) → PostgreSQL de Inventario en
// Testcontainers (migraciones de ../inventario). Los ids salen de una BD de
// Catálogo cargada con su módulo y de una de Organización con establecimientos
// y usuarios. No toca Keycloak ni el gRPC.
//
// Orden: (1) solo SELECT y solo las columnas listadas; (2) preparación
// SINTÉTICA en la copia (ids 9101+); (3) plan; (4) módulo desconocido o
// apagado; (5) carga, reejecución idéntica y verificación; (6) RLS y kardex;
// (7) con movimientos en la v2 no se escribe nada; (8) vaciar y recargar.
package integracion

import (
	"context"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sygns13/sisventas-v2-libs-go/datos"
	"github.com/sygns13/sisventas-v2-libs-go/tenant"
	"github.com/sygns13/sisventas-v2-libs-go/testkit"

	"github.com/sygns13/sisventas-v2-migracion-datos/internal/catalogo"
	"github.com/sygns13/sisventas-v2-migracion-datos/internal/inventario"
	"github.com/sygns13/sisventas-v2-migracion-datos/internal/legado"
)

// Empresa 9101: producto 9101 con lotes (stock en dos filas, 10 + 2.5; lotes
// repetidos que suman 12, uno sin recibir y uno borrado) y 9102 sin lotes con
// stock negativo. Empresa 9102: los lotes suman más que el stock → no se carga.
const preparacionInv = `
INSERT INTO empresas (id, ruc, razonsocial, activo, borrado) VALUES (9101, '20999999991', 'Sintética T9', 1, 0), (9102, '20999999992', 'Sintética T9 b', 1, 0);
INSERT INTO almacens (id, nombre, empresa_id, activo, borrado) VALUES (9101, 'Uno', 9101, 1, 0), (9102, 'Borrado', 9101, 1, 1), (9103, 'Otro', 9102, 1, 0);
INSERT INTO tipo_productos (id, tipo, empresa_id, activo, borrado) VALUES (9101, 'GENERAL', 9101, 1, 2), (9102, 'GENERAL', 9102, 1, 2);
INSERT INTO marcas (id, nombre, empresa_id, activo, borrado) VALUES (9101, 'SIN MARCA', 9101, 1, 2), (9102, 'SIN MARCA', 9102, 1, 2);
INSERT INTO unidads (id, nombre, cantidad, abreviatura, empresa_id, activo, borrado) VALUES
 (9101, 'Unidad', 1, 'Und.', 9101, 1, 0), (9102, 'Unidad', 1, 'Und.', 9102, 1, 0);
INSERT INTO productos (id, nombre, tipo_producto_id, marca_id, precio_compra, precio_unidad, codigo_unidad, codigo_producto, empresa_id, activo, borrado,
  afecto_isc, tipo_tasa_isc, tasa_isc, afecto_igv, stock_minimo, activo_lotes) VALUES
 (9101, 'Con lotes', 9101, 9101, 11.8, 20, '1234', '1234', 9101, 1, 0, 0, 0, 0, 1, 0, 1),
 (9102, 'Sin lotes', 9101, 9101, 5, 9, '1235', '1235', 9101, 1, 0, 0, 0, 0, 2, 0, 0),
 (9103, 'Lotes de más', 9102, 9102, 5, 9, '1236', '1236', 9102, 1, 0, 0, 0, 0, 1, 0, 1);
INSERT INTO detalle_unidad_productos (id, producto_id, unidad_id, codigo_unidad, precio, costo_compra, empresa_id, activo, borrado, almacen_id) VALUES
 (9101, 9101, 9101, '1234', 20, 11.8, 9101, 1, 0, 0),
 (9102, 9102, 9101, '1235', 9, 5, 9101, 1, 0, 0),
 (9103, 9101, 9101, '1237', 20, 23.6, 9101, 1, 0, 9101),
 (9104, 9103, 9102, '1236', 9, 5, 9102, 1, 0, 0);
INSERT INTO stocks (id, almacen_id, producto_id, cantidad, activo, borrado, empresa_id) VALUES
 (9101, 9101, 9101, 10, 1, 0, 9101), (9102, 9101, 9101, 2.5, 1, 0, 9101), (9103, 9101, 9102, -4, 1, 0, 9101),
 (9104, 9102, 9101, 7, 1, 0, 9101), (9105, 9103, 9103, 5, 1, 0, 9102);
INSERT INTO lotes (id, orden, nombre, fecha_ingreso, fecha_vencimiento, activo_vencimiento, producto_id, cantidad, empresa_id, activo, borrado, almacen_id) VALUES
 (9101, 1, 'Lote A', '2023-01-10', '2030-01-01', 1, 9101, 8, 9101, 1, 0, 9101),
 (9102, 2, 'LOTE a', '2023-02-10', '2030-01-01', 0, 9101, 4, 9101, 1, 0, 9101),
 (9103, 3, 'Compra', '2023-03-10', NULL, 0, 9101, 50, 9101, 2, 0, 9101),
 (9104, 4, 'Quitado', '2023-03-10', NULL, 0, 9101, 9, 9101, 1, 1, 9101),
 (9105, 1, 'Demás', '2023-03-10', NULL, 0, 9103, 6, 9102, 1, 0, 9103);
INSERT INTO retiro_entrada_productos (id, fecha, motivo, lote_id, hora, cantidad_real, user_id, empresa_id, activo, borrado, created_at, tipo, almacen_id, producto_id) VALUES
 (9101, '2023-01-10', 'Entrada', 9101, '21:30:00', 20, 9101, 9101, 1, 0, CONVERT_TZ('2023-01-11 02:30:00', '+00:00', @@session.time_zone), 1, 9101, 9101),
 (9102, '2023-01-31', 'Salida', 9104, '23:00:00', 5.5, 9999, 9101, 1, 0, CONVERT_TZ('2023-02-01 04:00:00', '+00:00', @@session.time_zone), 0, 9101, 9101),
 (9103, '2023-03-01', '', 0, '10:00:00', 3, 9101, 9101, 1, 0, NULL, 1, 9101, 9102);
`

const limpiezaInvSQL = `
DELETE FROM retiro_entrada_productos WHERE id > 9100;
DELETE FROM lotes WHERE id > 9100;
DELETE FROM stocks WHERE id > 9100;
` + limpiezaPreSQL

// snapsInv: doble del gRPC SolicitarSnapshots de Inventario (como snapsCat).
type snapsInv struct{ pool *pgxpool.Pool }

func (s snapsInv) Solicitar(ctx context.Context, tenants []string) (int, error) {
	for _, t := range tenants {
		tid := uuid.MustParse(t)
		if err := datos.InTenantTx(tenant.With(ctx, tid), s.pool, func(tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `INSERT INTO outbox (id, tenant_id, subject, tipo, payload) VALUES ($1, $2, $3, $4, '{}')`,
				uuid.New(), tid, "sv.inventario.inventario_snapshot.v1", inventario.TipoSnapshot)
			return err
		}); err != nil {
			return 0, err
		}
	}
	return len(tenants), nil
}

// fotoInv: las tablas cargadas de un tenant, completas.
func fotoInv(t *testing.T, ctx context.Context, pool *pgxpool.Pool, tid uuid.UUID) []string {
	t.Helper()
	var out []string
	if err := datos.InTenantTx(tenant.With(ctx, tid), pool, func(tx pgx.Tx) error {
		for _, tb := range []string{"existencias", "lotes", "documentos_movimiento", "movimientos", "costos_reposicion", "estado_tenant"} {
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

func TestInventario(t *testing.T) {
	lectura, admin := lecturaMySQL(t)
	migOrg, migCat, migInv := entorno(t, "SV_MIG_ORG_MIGRACIONES"), entorno(t, "SV_MIG_CAT_MIGRACIONES"), entorno(t, "SV_MIG_INV_MIGRACIONES")
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Minute)
	defer cancel()

	// (1) Solo SELECT, y solo las columnas listadas.
	t.Run("usuario de solo lectura", func(t *testing.T) {
		for _, q := range []string{"SELECT l.observacion FROM lotes l LIMIT 1", "SELECT s.user_id FROM stocks s LIMIT 1",
			"SELECT r.updated_at FROM retiro_entrada_productos r LIMIT 1", "SELECT l.precio_compra FROM detalle_ventas l LIMIT 1"} {
			var x any
			if err := lectura.QueryRowContext(ctx, q).Scan(&x); err == nil || !strings.Contains(err.Error(), "1143") {
				t.Errorf("%s: err = %v (se esperaba 1143)", q, err)
			}
		}
		for _, q := range []string{"UPDATE stocks SET cantidad = 0", "DELETE FROM lotes", "INSERT INTO retiro_entrada_productos (id) VALUES (9999)"} {
			if _, err := lectura.ExecContext(ctx, q); err == nil {
				t.Errorf("el usuario de lectura pudo ejecutar: %s", q)
			}
		}
	})

	// (2) Preparación sintética.
	if _, err := admin.ExecContext(ctx, limpiezaInvSQL+preparacionInv); err != nil {
		t.Fatalf("preparación: %v", err)
	}
	t.Cleanup(func() {
		lctx, c := context.WithTimeout(context.Background(), time.Minute)
		defer c()
		if _, err := admin.ExecContext(lctx, limpiezaInvSQL); err != nil {
			t.Errorf("limpieza SQL: %v", err)
		}
	})
	d, err := legado.LeerInventario(ctx, lectura)
	if err != nil {
		t.Fatalf("las consultas fijas leen alguna columna no permitida: %v", err)
	}
	mapeo, err := catalogo.LeerMapeoArchivo("../../mapeos/unidades-sunat.csv")
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []int64{9101, 9102} {
		mapeo = append(mapeo, catalogo.UnidadMapeo{LegacyID: id, Nombre: "Unidad", Abreviatura: "Und.", Factor: "1", Accion: catalogo.AccionMigrar,
			CodigoSunat: "NIU", Motivo: "sintética", Revisado: true})
	}

	pg, err := testkit.IniciarPostgres(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = pg.Terminar(context.Background()) })
	bdOrg, bdCat, bdInv := pg.BDConPlataforma(t), pg.BD(t), pg.BD(t)
	bdOrg.Migrar(t, os.DirFS(migOrg))
	bdCat.Migrar(t, os.DirFS(migCat))
	bdInv.Migrar(t, os.DirFS(migInv))
	org, appCat, app, owner := testkit.Pool(t, bdOrg.App), testkit.Pool(t, bdCat.App), testkit.Pool(t, bdInv.App), testkit.Pool(t, bdInv.Owner)

	// Ids v2: Catálogo con su módulo; Organización, con los almacenes no borrados y un usuario.
	t1, tS, tB := uuid.Must(uuid.NewV7()), uuid.Must(uuid.NewV7()), uuid.Must(uuid.NewV7())
	idp := orgsFijas{"1": t1, "9101": tS, "9102": tB}
	catBD := &catalogo.Destino{Pool: appCat}
	sunat, err := catBD.Catalogo(ctx)
	if err != nil {
		t.Fatal(err)
	}
	planCat := catalogo.Planificar(d.Catalogo, mapeo, sunat)
	if r, err := catalogo.Cargar(ctx, idp, catBD, snapsCat{appCat}, planCat); err != nil || len(r.Fallos) != 0 {
		t.Fatalf("catálogo: %v %+v", err, r.Fallos)
	}
	for legacy, tid := range map[int64]uuid.UUID{1: t1, 9101: tS, 9102: tB} {
		if err := datos.InTenantTx(tenant.With(ctx, tid), org, func(tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, `INSERT INTO empresas (id, ruc, razon_social, direccion_fiscal, ubigeo, estado, legacy_id)
SELECT $1, lpad($2::int::text, 11, '2'), 'Prueba', 'x', min(ubigeo), 'ACTIVA', $2::int FROM distritos`, tid, legacy); err != nil {
				return err
			}
			usuario := int64(2)
			if legacy != 1 {
				usuario = legacy
			}
			if _, err := tx.Exec(ctx, `INSERT INTO usuarios_empresa (id, tenant_id, email, nombres, apellidos, roles, estado, legacy_id)
VALUES ($1, $2, $1 || '@ejemplo.test', 'U', 'P', '{almacenero}', 'ACTIVO', $3)`, "sub-"+tid.String(), tid, usuario); err != nil {
				return err
			}
			n := 0
			for _, a := range d.Almacenes {
				if a.EmpresaID == nil || *a.EmpresaID != legacy || a.Borrado != nil && *a.Borrado == 1 {
					continue
				}
				if _, err := tx.Exec(ctx, `INSERT INTO establecimientos (id, tenant_id, nombre, codigo, codigo_sunat, es_punto_venta, es_almacen, direccion, ubigeo, legacy_id)
SELECT gen_random_uuid(), $1, 'Local ' || $2::int::text, $2::int::text, lpad($2::int::text, 4, '0'), true, true, 'x', min(ubigeo), $3 FROM distritos`, tid, n, a.ID); err != nil {
					return err
				}
				n++
			}
			return nil
		}); err != nil {
			t.Fatalf("organización de %d: %v", legacy, err)
		}
	}
	origen, destino, snaps := &inventario.Origen{Organizacion: org, Catalogo: appCat}, &inventario.Destino{Pool: app}, snapsInv{app}
	enTenant := func(tid uuid.UUID, sql string, dest []any, args ...any) error {
		return datos.InTenantTx(tenant.With(ctx, tid), app, func(tx pgx.Tx) error {
			if len(dest) == 0 {
				_, err := tx.Exec(ctx, sql, args...)
				return err
			}
			return tx.QueryRow(ctx, sql, args...).Scan(dest...)
		})
	}
	ejecutar := func(t *testing.T, tid uuid.UUID, sentencias ...string) {
		t.Helper()
		for _, q := range sentencias {
			if err := enTenant(tid, q, nil); err != nil {
				t.Fatalf("%s: %v", q, err)
			}
		}
	}

	// (3) Plan.
	plan := inventario.Planificar(d, planCat)
	t.Run("plan", func(t *testing.T) {
		if len(plan.Bloqueos) != 0 || len(plan.Empresas) != 3 {
			t.Fatalf("bloqueos %v, empresas %d", plan.Bloqueos, len(plan.Empresas))
		}
		// Legado real (snapshot): 23 stocks, 72 lotes y 83 movimientos; más los sintéticos.
		for tb, c := range map[string]inventario.Conteo{
			inventario.TablaStocks:  {Leidas: 28, Migradas: 23, Excluidas: 5},
			inventario.TablaLotes:   {Leidas: 77, Migradas: 68, Excluidas: 9},
			inventario.TablaRetiros: {Leidas: 86, Migradas: 80, Excluidas: 6},
		} {
			if *plan.Conteos[tb] != c {
				t.Errorf("%s: %+v, se esperaba %+v", tb, *plan.Conteos[tb], c)
			}
		}
		e, s, b := plan.Empresas[0], plan.Empresas[1], plan.Empresas[2]
		if len(e.Bloqueos) != 0 || len(e.Existencias) != 19 || slices.ContainsFunc(e.Lotes, func(l inventario.LotePlan) bool { return l.LegacyID == 0 }) {
			t.Errorf("empresa 1: bloqueos %v, %d existencias", e.Bloqueos, len(e.Existencias))
		}
		if len(b.Bloqueos) != 1 || !strings.Contains(b.Bloqueos[0], "suman 6 y el stock es 5") {
			t.Errorf("empresa 9102: %v", b.Bloqueos)
		}
		if !slices.Equal(s.Existencias, []inventario.ExistenciaPlan{
			{ProductoID: 9101, AlmacenID: 9101, ControlaLotes: true, StockLegado: "12.5", Fisico: "12.5", CostoPromedio: "20"},
			{ProductoID: 9102, AlmacenID: 9101, StockLegado: "-4", Fisico: "0", CostoPromedio: "5"}}) {
			t.Errorf("sintética = %+v", s.Existencias)
		}
		var lotes []string
		for _, l := range s.Lotes {
			lotes = append(lotes, l.Codigo+" "+l.Fisico+" "+l.FechaVencimiento)
		}
		if !slices.Equal(lotes, []string{"Lote A 8 2030-01-01", "LOTE a (9102) 4 ", "Compra 0 ", "AJUSTE-MIGRACION 0.5 "}) {
			t.Errorf("lotes = %q", lotes)
		}
	})

	// (4) Sin el estado del tenant o con el módulo apagado, la empresa no se carga.
	estado := func(tid uuid.UUID, on bool, e string) {
		t.Helper()
		if err := enTenant(tid, `INSERT INTO estado_tenant (tenant_id, modulo_on, estado, modulo_version) VALUES ($1, $2, $3, 1)
ON CONFLICT (tenant_id) DO UPDATE SET modulo_on = EXCLUDED.modulo_on, estado = EXCLUDED.estado`, nil, tid, on, e); err != nil {
			t.Fatal(err)
		}
	}
	estado(t1, false, "APAGADO")
	estado(tB, true, "INICIALIZANDO")
	r0, err := inventario.Cargar(ctx, idp, origen, destino, snaps, plan)
	if err != nil || len(r0.Fallos) != 3 || !strings.Contains(r0.Fallos[0].Motivo, "apagado") || !strings.Contains(r0.Fallos[1].Motivo, "no conoce") ||
		!strings.Contains(r0.Fallos[2].Motivo, "P-INV-07") || r0.BD.Total() != 0 || r0.SnapshotsEncolados != 0 {
		t.Fatalf("sin módulo: %v %+v", err, r0)
	}
	if n := len(fotoInv(t, ctx, app, t1)); n != 1 {
		t.Fatalf("con el módulo apagado escribió %d filas", n-1)
	}
	estado(t1, true, "INICIALIZANDO")
	estado(tS, true, "INICIALIZANDO")
	// De aquí en adelante, sin la empresa bloqueada (la verificación la da en rojo).
	conBloqueo := plan
	plan.Empresas = plan.Empresas[:2]

	// (5) Carga, reejecución idéntica y verificación.
	r1, err := inventario.Cargar(ctx, idp, origen, destino, snaps, plan)
	if err != nil || len(r1.Fallos) != 0 {
		t.Fatalf("carga: %v %+v", err, r1.Fallos)
	}
	if r1.BD.Existencias != 21 || r1.BD.Lotes != 68 || r1.BD.Activados != 2 || r1.SnapshotsEncolados != 2 || len(r1.Mapa.Lotes) != 67 {
		t.Errorf("primera carga = %+v, %d lotes en el mapa", r1.BD, len(r1.Mapa.Lotes))
	}
	foto := slices.Concat(fotoInv(t, ctx, app, t1), fotoInv(t, ctx, app, tS))
	d2, err := legado.LeerInventario(ctx, lectura)
	if err != nil {
		t.Fatal(err)
	}
	plan2 := inventario.Planificar(d2, planCat)
	plan2.Empresas = plan2.Empresas[:2]
	r2, err := inventario.Cargar(ctx, idp, origen, destino, snaps, plan2)
	if err != nil || len(r2.Fallos) != 0 || r2.BD.Total() != 0 || !slices.Equal(r1.Mapa.Lotes, r2.Mapa.Lotes) {
		t.Fatalf("reejecución: %v %+v", err, r2)
	}
	if !slices.Equal(foto, slices.Concat(fotoInv(t, ctx, app, t1), fotoInv(t, ctx, app, tS))) {
		t.Error("la reejecución cambió la BD")
	}
	verificar := func(t *testing.T, p inventario.Plan) inventario.Verificacion {
		t.Helper()
		v, err := inventario.Verificar(ctx, idp, origen, destino, p)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	verde := func(t *testing.T) {
		t.Helper()
		for _, c := range verificar(t, plan).Chequeos {
			if !c.OK {
				t.Errorf("en rojo: %s %v", c.Nombre, c.Detalle)
			}
		}
	}
	verde(t)
	if verificar(t, conBloqueo).OK {
		t.Error("la verificación debe reportar la empresa bloqueada")
	}

	// (6) RLS y kardex.
	t.Run("RLS y kardex", func(t *testing.T) {
		var existencias, ajenas, activos int
		if err := enTenant(tS, `SELECT (SELECT count(*) FROM existencias), (SELECT count(*) FROM movimientos WHERE tenant_id <> $1),
       (SELECT count(*) FROM estado_tenant WHERE estado = 'ACTIVO' AND version = 2)`,
			[]any{&existencias, &ajenas, &activos}, tS); err != nil {
			t.Fatal(err)
		}
		if existencias != 2 || ajenas != 0 || activos != 1 {
			t.Errorf("tenant sintético: %d existencias, %d movimientos ajenos, activos %d", existencias, ajenas, activos)
		}
		var kardex string
		if err := enTenant(tS, `SELECT string_agg(m.tipo || ' ' || trim_scale(m.cantidad_base) || ' ' || trim_scale(m.saldo_base) || ' ' ||
         CASE WHEN m.tipo = 'INICIAL' THEN 'hoy' ELSE m.fecha_negocio::text END || ' ' || (m.lote_id IS NOT NULL) || ' ' || split_part(d.creado_por, '-', 1),
         '; ' ORDER BY m.producto_id = e.producto_id DESC, m.registrado_en, m.id)
  FROM movimientos m JOIN documentos_movimiento d ON d.id = m.documento_id AND d.creado_en = m.registrado_en AND d.origen = 'LEGADO'
  CROSS JOIN (SELECT producto_id FROM lotes LIMIT 1) e`, []any{&kardex}); err != nil {
			t.Fatal(err)
		}
		// 9102 (usuario 9999, no migrado) → svc-migracion; el lote 9104 está borrado → sin lote.
		if quiere := "INGRESO_LIBRE 20 20 2023-01-10 true sub; RETIRO -5.5 14.5 2023-01-31 false svc; INICIAL -2 12.5 hoy false svc; " +
			"INGRESO_LIBRE 3 3 2023-03-01 false sub; INICIAL -3 0 hoy false svc"; kardex != quiere {
			t.Errorf("kardex = %s\nse esperaba %s", kardex, quiere)
		}
		var costo string
		if err := enTenant(tS, `SELECT string_agg(trim_scale(costo)::text, ' ' ORDER BY costo) FROM costos_reposicion`, []any{&costo}); err != nil || costo != "5 10" {
			t.Errorf("costos = %q %v", costo, err)
		}
	})

	// (7) Un movimiento de la v2: esa empresa no se toca; la otra sí.
	t.Run("movimientos en la v2", func(t *testing.T) {
		ejecutar(t, t1, `UPDATE existencias SET fisico = fisico + 1, version = version + 1 WHERE (producto_id, establecimiento_id) =
  (SELECT producto_id, establecimiento_id FROM existencias ORDER BY fisico DESC, producto_id LIMIT 1)`)
		antes := fotoInv(t, ctx, app, t1)
		r, err := inventario.Cargar(ctx, idp, origen, destino, snaps, plan)
		if err != nil || len(r.Fallos) != 1 || !strings.Contains(r.Fallos[0].Motivo, "inventario:vaciar") || r.SnapshotsEncolados != 1 || r.BD.Total() != 0 {
			t.Fatalf("%v %+v", err, r)
		}
		if !slices.Equal(antes, fotoInv(t, ctx, app, t1)) {
			t.Error("con diferencias, la empresa cambió")
		}
		if verificar(t, plan).OK {
			t.Error("la verificación debe detectar el cambio")
		}
		// Apagar y volver a encender exige un conteo: la recarga no lo salta.
		estado(tS, true, "INICIALIZANDO")
		if r, err := inventario.Cargar(ctx, idp, origen, destino, snaps, plan); err != nil || len(r.Fallos) != 2 || !strings.Contains(r.Fallos[1].Motivo, "volvió a encender") {
			t.Fatalf("%v %+v", err, r)
		}
	})

	// (8) inventario-vaciar (rol _owner).
	t.Run("vaciar y recargar", func(t *testing.T) {
		ajeno := uuid.Must(uuid.NewV7())
		estado(ajeno, true, "ACTIVO")
		ejecutar(t, ajeno, `INSERT INTO existencias (tenant_id, producto_id, establecimiento_id) VALUES (current_setting('app.tenant_id')::uuid, gen_random_uuid(), gen_random_uuid())`)
		antes := len(fotoInv(t, ctx, app, t1))
		ts, err := inventario.Vaciar(ctx, owner, uuid.Nil, false)
		if err != nil || len(ts) != 2 || ts[0].Filas != 0 || ts[0].Migrados == 0 || len(fotoInv(t, ctx, app, t1)) != antes {
			t.Fatalf("listar: %v %+v", err, ts)
		}
		if ts, err := inventario.Vaciar(ctx, owner, tS, true); err != nil || len(ts) != 1 || ts[0].Filas == 0 || len(fotoInv(t, ctx, app, t1)) != antes {
			t.Fatalf("vaciar uno: %v %+v", err, ts)
		}
		if _, err := inventario.Vaciar(ctx, owner, uuid.Nil, true); err != nil {
			t.Fatal(err)
		}
		if a, b, c := len(fotoInv(t, ctx, app, t1)), len(fotoInv(t, ctx, app, tS)), len(fotoInv(t, ctx, app, ajeno)); a != 1 || b != 1 || c != 2 { // queda estado_tenant
			t.Errorf("tras vaciar: empresa 1 %d, sintética %d, ajeno %d filas", a, b, c)
		}
		if r, err := inventario.Cargar(ctx, idp, origen, destino, snaps, plan); err != nil || len(r.Fallos) != 0 || r.BD != r1.BD {
			t.Fatalf("recarga: %v %+v", err, r)
		}
		verde(t)
		// La versión del estado no retrocede: quien lo replica descarta las anteriores.
		var version int
		if err := enTenant(t1, `SELECT version FROM estado_tenant`, []any{&version}); err != nil || version != 4 {
			t.Errorf("versión del estado = %d %v", version, err)
		}
	})
}
