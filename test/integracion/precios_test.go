//go:build integracion

// Integración del módulo precios (06-precios-promociones T9): MySQL de prueba
// (mysql-prueba; nunca el del host) → PostgreSQL de Precios en Testcontainers
// (migraciones de ../precios-promociones). Los ids salen de una BD de Catálogo
// cargada con su módulo y de una de Organización con los establecimientos. No
// toca Keycloak ni el gRPC: el motor es un doble que lee la BD (las ventas de
// muestra se cotizan con el real en la corrida contra el stack).
//
// Orden: (1) solo SELECT y solo las columnas listadas; (2) preparación
// SINTÉTICA en la copia (ids 9101+); (3) plan y TRUNCATE real de MySQL (R262);
// (4) carga, reejecución idéntica y verificación; (5) RLS; (6) lo editado en
// la v2 vuelve al legado y lo creado se conserva; (7) conflicto con lo creado
// en la v2: no se escribe nada; (8) vaciar y recargar.
package integracion

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/sygns13/sisventas-v2-libs-go/datos"
	"github.com/sygns13/sisventas-v2-libs-go/tenant"
	"github.com/sygns13/sisventas-v2-libs-go/testkit"

	"github.com/sygns13/sisventas-v2-migracion-datos/internal/catalogo"
	"github.com/sygns13/sisventas-v2-migracion-datos/internal/legado"
	"github.com/sygns13/sisventas-v2-migracion-datos/internal/precios"
	pb "github.com/sygns13/sisventas-v2-migracion-datos/internal/snapshots/pb/sv/precios/v1"
)

// Empresa 9101 sin ventas ni created_at: producto 9101 sin precio en la unidad
// base (se usa el del producto) ni en la caja (se deriva), con precio en el
// almacén 9101 y sin él en el 9102.
const preparacionPre = `
INSERT INTO empresas (id, ruc, razonsocial, activo, borrado) VALUES (9101, '20999999991', 'Sintética T9', 1, 0);
INSERT INTO almacens (id, nombre, empresa_id, activo, borrado) VALUES (9101, 'Uno', 9101, 1, 0), (9102, 'Dos', 9101, 1, 0);
INSERT INTO tipo_productos (id, tipo, empresa_id, activo, borrado) VALUES (9101, 'GENERAL', 9101, 1, 2);
INSERT INTO marcas (id, nombre, empresa_id, activo, borrado) VALUES (9101, 'SIN MARCA', 9101, 1, 2);
INSERT INTO unidads (id, nombre, cantidad, abreviatura, empresa_id, activo, borrado) VALUES
 (9101, 'Unidad', 1, 'Und.', 9101, 1, 0), (9102, 'Caja X6', 6, 'Cja', 9101, 1, 0);
INSERT INTO productos (id, nombre, tipo_producto_id, marca_id, precio_compra, precio_unidad, codigo_unidad, codigo_producto, empresa_id, activo, borrado,
  afecto_isc, tipo_tasa_isc, tasa_isc, afecto_igv, stock_minimo) VALUES
 (9101, 'Producto 01', 9101, 9101, 1, 7.6, '1234', '1234', 9101, 1, 0, 0, 0, 0, 1, 0);
INSERT INTO detalle_unidad_productos (id, producto_id, unidad_id, codigo_unidad, precio, empresa_id, activo, borrado, almacen_id) VALUES
 (9101, 9101, 9101, '1234', NULL, 9101, 1, 0, 0),
 (9102, 9101, 9102, '1235', NULL, 9101, 1, 0, 0),
 (9103, 9101, 9101, '1236', 6.55, 9101, 1, 0, 9101),
 (9104, 9101, 9101, '1237', NULL, 9101, 1, 0, 9102);
`

const limpiezaPreSQL = `
DELETE FROM almacens WHERE id > 9100;
` + limpiezaCatSQL

// migrarPrecios aplica las migraciones de Precios: el DDL común es el mismo de
// libs-go; las propias no son goose (las aplica sv_plataforma, en Rust).
func migrarPrecios(t *testing.T, ctx context.Context, bd *testkit.BD, dir string) {
	t.Helper()
	bd.Migrar(t, nil)
	archivos, err := filepath.Glob(filepath.Join(dir, "*.sql"))
	if err != nil || len(archivos) == 0 {
		t.Fatalf("migraciones de precios en %s: %v", dir, err)
	}
	conn, err := pgx.Connect(ctx, bd.Owner)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close(ctx) }()
	for _, a := range archivos { // Glob los da en orden
		sql, err := os.ReadFile(a)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := conn.PgConn().Exec(ctx, string(sql)).ReadAll(); err != nil {
			t.Fatalf("%s: %v", filepath.Base(a), err)
		}
	}
}

// snapsPre: doble del gRPC SolicitarSnapshots de Precios (como snapsCat).
type snapsPre struct{ pool *pgxpool.Pool }

func (s snapsPre) Solicitar(ctx context.Context, tenants []string) (int, error) {
	for _, t := range tenants {
		tid := uuid.MustParse(t)
		if err := datos.InTenantTx(tenant.With(ctx, tid), s.pool, func(tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `INSERT INTO outbox (id, tenant_id, subject, tipo, payload) VALUES ($1, $2, $3, $4, '{}')`,
				uuid.New(), tid, "sv.precios.precios-snapshot.v1", precios.TipoSnapshot)
			return err
		}); err != nil {
			return 0, err
		}
	}
	return len(tenants), nil
}

// motorBD: doble del motor para una unidad por línea. Aplica R455 sobre la BD:
// el precio propio de la lista del establecimiento y, si no, el de la
// predeterminada (o el de la lista pedida).
type motorBD struct{ pool *pgxpool.Pool }

func (m motorBD) Cotizar(ctx context.Context, r *pb.CotizarRequest) (*pb.CotizarResponse, error) {
	res := &pb.CotizarResponse{Totales: &pb.Totales{}}
	var sinPrecio []*pb.ErrorLinea
	err := datos.InTenantTx(tenant.With(ctx, uuid.MustParse(r.GetTenantId())), m.pool, func(tx pgx.Tx) error {
		for _, l := range r.GetLineas() {
			c := &pb.LineaCalculada{LineaId: l.GetLineaId(), Icbper: "0"}
			if err := tx.QueryRow(ctx, `SELECT l.id::text, round(i.valor, 2)::text
FROM items_lista i JOIN listas_precios l ON l.id = i.lista_id LEFT JOIN lista_establecimientos e ON e.lista_id = l.id
WHERE i.producto_unidad_id = $1::text::uuid AND i.valor IS NOT NULL AND l.activo AND l.vigente_desde <= $2::text::date
  AND CASE WHEN $3 <> '' THEN l.id::text = $3 ELSE l.predeterminada OR e.establecimiento_id::text = $4 END
ORDER BY e.establecimiento_id NULLS LAST LIMIT 1`, l.GetProductoUnidadId(), r.GetFecha(), r.GetListaId(), r.GetEstablecimientoId()).
				Scan(&c.ListaId, &c.Total); errors.Is(err, pgx.ErrNoRows) {
				sinPrecio = append(sinPrecio, &pb.ErrorLinea{LineaId: l.GetLineaId(), Codigo: "PRECIO_NO_DEFINIDO"})
			} else if err != nil {
				return err
			}
			res.Lineas = append(res.Lineas, c)
		}
		return nil
	})
	if err != nil || len(sinPrecio) == 0 {
		return res, err
	}
	s, err := status.New(codes.FailedPrecondition, "cotización rechazada").WithDetails(&pb.DetalleRechazo{Errores: sinPrecio})
	if err != nil {
		return nil, err
	}
	return nil, s.Err()
}

// fotoPre: las tablas cargadas de un tenant, completas.
func fotoPre(t *testing.T, ctx context.Context, pool *pgxpool.Pool, tid uuid.UUID) []string {
	t.Helper()
	var out []string
	if err := datos.InTenantTx(tenant.With(ctx, tid), pool, func(tx pgx.Tx) error {
		for _, tb := range []string{"listas_precios", "lista_establecimientos", "items_lista", "promociones", "politica_descuento"} {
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

func TestPrecios(t *testing.T) {
	lectura, admin := lecturaMySQL(t)
	migOrg, migCat, migPre := entorno(t, "SV_MIG_ORG_MIGRACIONES"), entorno(t, "SV_MIG_CAT_MIGRACIONES"), entorno(t, "SV_MIG_PRE_MIGRACIONES")
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Minute)
	defer cancel()

	// (1) Solo SELECT, y solo las columnas listadas.
	t.Run("usuario de solo lectura", func(t *testing.T) {
		for _, q := range []string{"SELECT v.cliente_id FROM ventas v LIMIT 1", "SELECT l.precio_compra FROM detalle_ventas l LIMIT 1",
			"SELECT p.precio_compra FROM productos p LIMIT 1", "SELECT d.costo_compra FROM detalle_unidad_productos d LIMIT 1"} {
			var x any
			if err := lectura.QueryRowContext(ctx, q).Scan(&x); err == nil || !strings.Contains(err.Error(), "1143") {
				t.Errorf("%s: err = %v (se esperaba 1143)", q, err)
			}
		}
		for _, q := range []string{"UPDATE detalle_ventas SET precio_venta = 1", "DELETE FROM ventas", "UPDATE productos SET precio_unidad = 1"} {
			if _, err := lectura.ExecContext(ctx, q); err == nil {
				t.Errorf("el usuario de lectura pudo ejecutar: %s", q)
			}
		}
	})

	// (2) Preparación sintética.
	if _, err := admin.ExecContext(ctx, limpiezaPreSQL+preparacionPre); err != nil {
		t.Fatalf("preparación: %v", err)
	}
	t.Cleanup(func() {
		lctx, c := context.WithTimeout(context.Background(), time.Minute)
		defer c()
		if _, err := admin.ExecContext(lctx, limpiezaPreSQL); err != nil {
			t.Errorf("limpieza SQL: %v", err)
		}
	})
	d, err := legado.LeerPrecios(ctx, lectura)
	if err != nil {
		t.Fatalf("las consultas fijas leen alguna columna no permitida: %v", err)
	}
	mapeo, err := catalogo.LeerMapeoArchivo("../../mapeos/unidades-sunat.csv")
	if err != nil {
		t.Fatal(err)
	}
	mapeo = append(mapeo,
		catalogo.UnidadMapeo{LegacyID: 9101, Nombre: "Unidad", Abreviatura: "Und.", Factor: "1", Accion: catalogo.AccionMigrar, CodigoSunat: "NIU", Motivo: "sintética", Revisado: true},
		catalogo.UnidadMapeo{LegacyID: 9102, Nombre: "Caja X6", Abreviatura: "Cja", Factor: "6", Accion: catalogo.AccionMigrar, CodigoSunat: "BX", Motivo: "sintética", Revisado: true})

	pg, err := testkit.IniciarPostgres(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = pg.Terminar(context.Background()) })
	bdOrg, bdCat, bdPre := pg.BDConPlataforma(t), pg.BD(t), pg.BD(t)
	bdOrg.Migrar(t, os.DirFS(migOrg))
	bdCat.Migrar(t, os.DirFS(migCat))
	migrarPrecios(t, ctx, bdPre, migPre)
	org, appCat, app, owner := testkit.Pool(t, bdOrg.App), testkit.Pool(t, bdCat.App), testkit.Pool(t, bdPre.App), testkit.Pool(t, bdPre.Owner)

	// Ids v2: Catálogo con su módulo; Organización, con los establecimientos de cada almacén no borrado.
	t1, tS := uuid.Must(uuid.NewV7()), uuid.Must(uuid.NewV7())
	idp := orgsFijas{"1": t1, "9101": tS}
	catBD := &catalogo.Destino{Pool: appCat}
	sunat, err := catBD.Catalogo(ctx)
	if err != nil {
		t.Fatal(err)
	}
	planCat := catalogo.Planificar(d.Catalogo, mapeo, sunat)
	if r, err := catalogo.Cargar(ctx, idp, catBD, snapsCat{appCat}, planCat); err != nil || len(r.Fallos) != 0 {
		t.Fatalf("catálogo: %v %+v", err, r.Fallos)
	}
	for legacy, tid := range map[int64]uuid.UUID{1: t1, 9101: tS} {
		if err := datos.InTenantTx(tenant.With(ctx, tid), org, func(tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, `INSERT INTO empresas (id, ruc, razon_social, direccion_fiscal, ubigeo, estado, legacy_id)
SELECT $1, lpad($2::int::text, 11, '2'), 'Prueba', 'x', min(ubigeo), 'ACTIVA', $2::int FROM distritos`, tid, legacy); err != nil {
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
			t.Fatalf("establecimientos de %d: %v", legacy, err)
		}
	}
	origen, destino, snaps, motor := &precios.Origen{Organizacion: org, Catalogo: appCat}, &precios.Destino{Pool: app}, snapsPre{app}, motorBD{app}

	// (3) Plan.
	plan := precios.Planificar(d, planCat, time.Now())
	t.Run("plan", func(t *testing.T) {
		if len(plan.Bloqueos) != 0 || len(plan.Empresas) != 2 || plan.Conteo != (precios.Conteo{Leidas: 31, Migradas: 21, Excluidas: 10}) {
			t.Fatalf("bloqueos %v, empresas %d, conteo %+v", plan.Bloqueos, len(plan.Empresas), plan.Conteo)
		}
		e, s := plan.Empresas[0], plan.Empresas[1]
		var refs []string
		for _, l := range e.Listas {
			refs = append(refs, l.Ref)
		}
		if !slices.Equal(refs, []string{"general", "almacen:1", "almacen:20", "almacen:24"}) || len(e.Listas[0].Items) != 16 || e.Listas[0].VigenteDesde != "2023-09-08" {
			t.Errorf("empresa 1: %v, %d ítems desde %s", refs, len(e.Listas[0].Items), e.Listas[0].VigenteDesde)
		}
		var muestra []int64
		for _, v := range e.Muestra {
			muestra = append(muestra, v.LegacyID)
		}
		if !slices.Equal(muestra, []int64{461, 460, 459, 458, 457, 456, 455, 454, 451, 450}) {
			t.Errorf("muestra = %v", muestra)
		}
		if len(s.Listas) != 2 || len(s.Listas[0].Items) != 1 || s.Listas[0].Items[0].Valor != "7.6" || s.Listas[1].Items[0].Valor != "6.55" ||
			s.OrigenFecha != legado.OrigenCorrida {
			t.Errorf("sintética = %+v", s)
		}
		if len(s.Derivados) != 1 || s.Derivados[0].Legado != "45.59" || s.Derivados[0].V2 != "45.60" || !s.Derivados[0].EnV2 {
			t.Errorf("derivados = %+v", s.Derivados)
		}
	})
	t.Run("TruncarDouble = TRUNCATE de MySQL", func(t *testing.T) {
		rows, err := admin.QueryContext(ctx, `SELECT p.precio_unidad, u.cantidad, CAST(TRUNCATE(p.precio_unidad * u.cantidad, 2) AS DECIMAL(20,2))
FROM productos p JOIN unidads u ON u.empresa_id = p.empresa_id WHERE p.precio_unidad IS NOT NULL AND u.cantidad IS NOT NULL`)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = rows.Close() }()
		n := 0
		for rows.Next() {
			var (
				precio, factor float64
				quiere         string
			)
			if err := rows.Scan(&precio, &factor, &quiere); err != nil {
				t.Fatal(err)
			}
			if v := precios.TruncarDouble(precio, factor); v != quiere {
				t.Errorf("%v × %v = %s, MySQL da %s", precio, factor, v, quiere)
			}
			n++
		}
		if rows.Err() != nil || n < 50 {
			t.Errorf("%d pares comparados: %v", n, rows.Err())
		}
	})

	// (4) Carga, reejecución idéntica y verificación.
	r1, err := precios.Cargar(ctx, idp, origen, destino, snaps, plan)
	if err != nil || len(r1.Fallos) != 0 {
		t.Fatalf("carga: %v %+v", err, r1.Fallos)
	}
	if r1.BD != (precios.Cambios{ListasCreadas: 6, ItemsCreados: 21}) || r1.SnapshotsEncolados != 2 || len(r1.Mapa.Listas) != 6 {
		t.Errorf("primera carga = %+v", r1)
	}
	foto := slices.Concat(fotoPre(t, ctx, app, t1), fotoPre(t, ctx, app, tS))
	maniana := precios.Planificar(d, planCat, time.Now().AddDate(0, 0, 1)) // la fecha de la corrida no mueve la vigencia
	r2, err := precios.Cargar(ctx, idp, origen, destino, snaps, maniana)
	if err != nil || len(r2.Fallos) != 0 || r2.BD.Total() != 0 || len(r2.Mapa.Listas) != 6 {
		t.Fatalf("reejecución: %v %+v", err, r2)
	}
	for i := range r1.Mapa.Listas {
		if a, b := r1.Mapa.Listas[i], r2.Mapa.Listas[i]; a.ID != b.ID || a.LegacyRef != b.LegacyRef || a.TenantID != b.TenantID {
			t.Errorf("la reejecución cambió el mapa: %+v → %+v", a, b)
		}
	}
	if !slices.Equal(foto, slices.Concat(fotoPre(t, ctx, app, t1), fotoPre(t, ctx, app, tS))) {
		t.Error("la reejecución cambió la BD")
	}
	sinVentas := plan // las ventas necesitan el motor real (impuestos): se cotizan en la corrida contra el stack
	sinVentas.Empresas = slices.Clone(plan.Empresas)
	for i := range sinVentas.Empresas {
		sinVentas.Empresas[i].Muestra = nil
	}
	verificar := func(t *testing.T) precios.Verificacion {
		t.Helper()
		v, err := precios.Verificar(ctx, idp, origen, destino, motor, sinVentas)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	verde := func(t *testing.T) {
		t.Helper()
		for _, c := range verificar(t).Chequeos {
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
	ejecutar := func(t *testing.T, tid uuid.UUID, sentencias ...string) {
		t.Helper()
		for _, q := range sentencias {
			if err := enTenant(tid, q, nil); err != nil {
				t.Fatalf("%s: %v", q, err)
			}
		}
	}

	// (5) RLS.
	t.Run("RLS", func(t *testing.T) {
		var listas, ajenas, items int
		if err := enTenant(tS, `SELECT count(*), count(*) FILTER (WHERE tenant_id <> $1), (SELECT count(*) FROM items_lista) FROM listas_precios`,
			[]any{&listas, &ajenas, &items}, tS); err != nil {
			t.Fatal(err)
		}
		if listas != 2 || ajenas != 0 || items != 2 {
			t.Errorf("tenant sintético: %d listas (%d ajenas), %d ítems", listas, ajenas, items)
		}
	})

	// (6) R243: lo editado vuelve al legado; lo creado en la v2 se conserva.
	const listaPropia = `INSERT INTO listas_precios (id, tenant_id, nombre, incluye_impuesto, vigente_desde)
VALUES (gen_random_uuid(), current_setting('app.tenant_id')::uuid, 'Mayorista', true, '2026-01-01')`
	t.Run("reejecución sobre datos editados", func(t *testing.T) {
		ejecutar(t, t1, listaPropia,
			`UPDATE items_lista SET valor = 99, version = version + 1 WHERE producto_unidad_id = (SELECT producto_unidad_id FROM items_lista WHERE valor = 7.6)`,
			`UPDATE items_lista SET valor = NULL, version = version + 1 WHERE valor = 66`,
			// Dos listas que intercambian el nombre, una sin su establecimiento.
			`UPDATE listas_precios SET nombre = 'tmp' WHERE legacy_ref = 'almacen:20'`,
			`UPDATE listas_precios SET nombre = 'Establecimiento asdsadsad sadsa', activo = false WHERE legacy_ref = 'almacen:24'`,
			`UPDATE listas_precios SET nombre = 'Establecimiento asdsa2', derivar_por_factor = true WHERE legacy_ref = 'almacen:20'`,
			`DELETE FROM lista_establecimientos WHERE lista_id = (SELECT id FROM listas_precios WHERE legacy_ref = 'almacen:20')`,
			`INSERT INTO politica_descuento (tenant_id, rol, tope_porcentaje) VALUES (current_setting('app.tenant_id')::uuid, 'cajero', 5)`)
		if verificar(t).OK {
			t.Fatal("la verificación debe detectar lo editado")
		}
		r, err := precios.Cargar(ctx, idp, origen, destino, snaps, plan)
		// 99 afecta al ítem del producto 8 en General y en el almacén 1 (misma unidad).
		if err != nil || len(r.Fallos) != 0 || r.BD != (precios.Cambios{ListasActualizadas: 2, ItemsActualizados: 3}) {
			t.Fatalf("reejecución: %v %+v", err, r)
		}
		var propias, version, topes int
		if err := enTenant(t1, `SELECT (SELECT count(*) FROM listas_precios WHERE legacy_ref IS NULL), (SELECT version FROM items_lista WHERE valor = 66),
       (SELECT count(*) FROM politica_descuento)`, []any{&propias, &version, &topes}); err != nil || propias != 1 || version != 3 || topes != 1 {
			t.Errorf("propias %d, versión del ítem %d, topes %d: %v", propias, version, topes, err)
		}
		verde(t)
		if r, err := precios.Cargar(ctx, idp, origen, destino, snaps, plan); err != nil || r.BD.Total() != 0 {
			t.Errorf("la siguiente corrida no debe cambiar nada: %v %+v", err, r.BD)
		}
	})

	// (7) Conflicto: esa empresa no se toca; la otra sí se carga.
	t.Run("otra lista predeterminada", func(t *testing.T) {
		ejecutar(t, t1, `UPDATE listas_precios SET predeterminada = false WHERE legacy_ref = 'general'`,
			`UPDATE listas_precios SET predeterminada = true WHERE nombre = 'Mayorista'`, `UPDATE items_lista SET valor = 77 WHERE valor = 66`)
		antes := fotoPre(t, ctx, app, t1)
		r, err := precios.Cargar(ctx, idp, origen, destino, snaps, plan)
		if err != nil || len(r.Fallos) != 1 || !strings.Contains(r.Fallos[0].Motivo, `"Mayorista"`) || r.SnapshotsEncolados != 1 {
			t.Fatalf("%v %+v", err, r)
		}
		if !slices.Equal(antes, fotoPre(t, ctx, app, t1)) {
			t.Error("con conflicto, la empresa cambió")
		}
	})

	// (8) precios-vaciar (rol _owner).
	t.Run("vaciar y recargar", func(t *testing.T) {
		ajeno := uuid.Must(uuid.NewV7())
		ejecutar(t, ajeno, listaPropia)
		ejecutar(t, t1, `INSERT INTO promociones (id, tenant_id, nombre, tipo, regla, beneficio_tipo, beneficio_valor, vigente_desde, vigente_hasta)
VALUES (gen_random_uuid(), current_setting('app.tenant_id')::uuid, 'Promo', 'PRODUCTO', '{}', 'PORCENTAJE', 5, now(), now() + interval '1 day')`)
		antes := len(fotoPre(t, ctx, app, t1))
		ts, err := precios.Vaciar(ctx, owner, uuid.Nil, false)
		if err != nil || len(ts) != 2 || ts[0].Filas != 0 || len(fotoPre(t, ctx, app, t1)) != antes {
			t.Fatalf("listar: %v %+v", err, ts)
		}
		if i := slices.IndexFunc(ts, func(x precios.TenantMigrado) bool { return x.TenantID == t1 }); ts[i].Migradas != 4 || ts[i].Propias != 1 || ts[i].Promociones != 1 {
			t.Errorf("tenant 1 = %+v", ts[i])
		}
		if ts, err := precios.Vaciar(ctx, owner, tS, true); err != nil || len(ts) != 1 || ts[0].Filas == 0 || len(fotoPre(t, ctx, app, t1)) != antes {
			t.Fatalf("vaciar uno: %v %+v", err, ts)
		}
		if _, err := precios.Vaciar(ctx, owner, uuid.Nil, true); err != nil {
			t.Fatal(err)
		}
		if a, b, c := len(fotoPre(t, ctx, app, t1)), len(fotoPre(t, ctx, app, tS)), len(fotoPre(t, ctx, app, ajeno)); a != 0 || b != 0 || c != 1 {
			t.Errorf("tras vaciar: empresa 1 %d, sintética %d, ajeno %d filas", a, b, c)
		}
		if r, err := precios.Cargar(ctx, idp, origen, destino, snaps, plan); err != nil || len(r.Fallos) != 0 || r.BD.ItemsCreados != 21 {
			t.Fatalf("recarga: %v %+v", err, r)
		}
		verde(t)
	})
}
