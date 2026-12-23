//go:build integracion

// Integración del módulo clientes (05-clientes T8): MySQL de prueba
// (mysql-prueba; nunca el del host) → PostgreSQL de Clientes en Testcontainers
// (migraciones de ../clientes). No toca Keycloak: el tenant_id de cada empresa
// sale de un doble (la corrida contra el stack usa el IdP y el gRPC reales).
//
// Orden: (1) solo SELECT, y solo las columnas listadas; (2) preparación
// SINTÉTICA en la copia (ids 9101+); (3) plan; (4) carga, con "Clientes varios"
// ya creado por el servicio en un tenant; (5) reejecución idéntica; (6)
// verificación en verde; (7) RLS y condición SUNAT; (8) lo editado en la v2
// vuelve al legado y lo que el legado no tiene se conserva; (9) documento ya
// usado en la v2; (10) vaciar y recargar.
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

	"github.com/sygns13/sisventas-v2-migracion-datos/internal/clientes"
	"github.com/sygns13/sisventas-v2-migracion-datos/internal/legado"
)

// 9101 repite el documento del cliente 1 de la empresa 1 (otro tenant).
const preparacionCli = `
INSERT INTO empresas (id, ruc, razonsocial, activo, borrado) VALUES (9101, '20999999991', 'Sintética T8', 1, 0), (9102, '20999999992', 'Con repetidos', 1, 0);
INSERT INTO clientes (id, nombre, tipo_documento_id, documento, direccion, correo1, correo2, empresa_id, activo, borrado) VALUES
 (9101, 'Sintético DNI', 2, '48951254', 'Av. Ñandú 1', 'uno@ejemplo.test', 'UNO@ejemplo.test', 9101, 1, 0),
 (9102, 'Sintético RUC', 4, '20 100047218', NULL, NULL, 'dos@ejemplo.test', 9101, 1, 0),
 (9103, 'Partida', 6, '123', NULL, NULL, NULL, 9101, 1, 0),
 (9104, 'Repetido A', 2, '11111111', NULL, NULL, NULL, 9102, 1, 0),
 (9105, 'Repetido B', 2, '11111111', NULL, NULL, NULL, 9102, 1, 0);
`

const limpiezaCliSQL = `
DELETE FROM clientes WHERE id > 9100;
DELETE FROM empresas WHERE id > 9100;
`

// snapsCli: doble del gRPC SolicitarSnapshots de Clientes.
type snapsCli struct{ pool *pgxpool.Pool }

func (s snapsCli) Solicitar(ctx context.Context, tenants []string) (int, error) {
	for _, t := range tenants {
		tid := uuid.MustParse(t)
		if err := datos.InTenantTx(tenant.With(ctx, tid), s.pool, func(tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `INSERT INTO outbox (id, tenant_id, subject, tipo, payload) VALUES ($1, $2, $3, $4, '{}')`,
				uuid.New(), tid, "sv.clientes.clientes-snapshot.v1", clientes.TipoSnapshot)
			return err
		}); err != nil {
			return 0, err
		}
	}
	return len(tenants), nil
}

func TestClientes(t *testing.T) {
	lectura, admin := lecturaMySQL(t)
	migraciones := entorno(t, "SV_MIG_CLI_MIGRACIONES")
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Minute)
	defer cancel()

	// (1)
	t.Run("usuario de solo lectura", func(t *testing.T) {
		var x any
		if err := lectura.QueryRowContext(ctx, "SELECT c.user_id FROM clientes c LIMIT 1").Scan(&x); err == nil || !strings.Contains(err.Error(), "1143") {
			t.Errorf("user_id: err = %v (se esperaba 1143)", err)
		}
		for _, q := range []string{"UPDATE clientes SET activo = activo", "DELETE FROM clientes", "INSERT INTO clientes (id, tipo_documento_id, documento) VALUES (9999, 2, 'x')"} {
			if _, err := lectura.ExecContext(ctx, q); err == nil {
				t.Errorf("el usuario de lectura pudo ejecutar: %s", q)
			}
		}
	})

	// (2)
	if _, err := admin.ExecContext(ctx, limpiezaCliSQL+preparacionCli); err != nil {
		t.Fatalf("preparación: %v", err)
	}
	t.Cleanup(func() {
		lctx, c := context.WithTimeout(context.Background(), time.Minute)
		defer c()
		if _, err := admin.ExecContext(lctx, limpiezaCliSQL); err != nil {
			t.Errorf("limpieza SQL: %v", err)
		}
	})
	d, err := legado.LeerClientes(ctx, lectura)
	if err != nil {
		t.Fatalf("las consultas fijas leen alguna columna no permitida: %v", err)
	}

	pg, err := testkit.IniciarPostgres(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = pg.Terminar(context.Background()) })
	bd := pg.BD(t)
	bd.Migrar(t, os.DirFS(migraciones))
	app, owner := testkit.Pool(t, bd.App), testkit.Pool(t, bd.Owner)
	destino := &clientes.Destino{Pool: app}
	cat, err := destino.Catalogo(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t1, tS, tR := uuid.Must(uuid.NewV7()), uuid.Must(uuid.NewV7()), uuid.Must(uuid.NewV7())
	idp, snaps := orgsFijas{"1": t1, "9101": tS, "9102": tR}, snapsCli{app}
	enTenant := func(tid uuid.UUID, sql string, dest []any, args ...any) error {
		return datos.InTenantTx(tenant.With(ctx, tid), app, func(tx pgx.Tx) error {
			if len(dest) == 0 {
				_, err := tx.Exec(ctx, sql, args...)
				return err
			}
			return tx.QueryRow(ctx, sql, args...).Scan(dest...)
		})
	}
	ejecutar := func(tid uuid.UUID, sql string, args ...any) {
		t.Helper()
		if err := enTenant(tid, sql, nil, args...); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	// foto: todas las filas, completas (ids, versiones y fechas).
	foto := func(tids ...uuid.UUID) []string {
		t.Helper()
		var out []string
		for _, tid := range tids {
			var l []string
			if err := enTenant(tid, `SELECT coalesce(array_agg(to_jsonb(c)::text ORDER BY id), '{}') FROM clientes c`, []any{&l}); err != nil {
				t.Fatal(err)
			}
			out = append(out, l...)
		}
		return out
	}

	// (3) Plan: 35 del snapshot; la empresa 9102 queda bloqueada y las demás no.
	plan := clientes.Planificar(d, cat)
	t.Run("plan", func(t *testing.T) {
		if len(plan.Empresas) != 3 || plan.Conteo != (clientes.Conteo{Leidas: 40, Migradas: 33, Excluidas: 7}) {
			t.Fatalf("empresas %d, conteo %+v", len(plan.Empresas), plan.Conteo)
		}
		e := plan.Empresas[0]
		if len(e.Clientes) != 28 || e.VariosLegacyID == nil || *e.VariosLegacyID != 33 {
			t.Errorf("empresa 1: %d clientes, varios %v", len(e.Clientes), e.VariosLegacyID)
		}
		var borrados, invalidos, inactivos []int64
		for _, x := range plan.Excluidos {
			if x.Motivo == clientes.MotivoBorrado {
				borrados = append(borrados, x.LegacyID)
			}
		}
		for _, x := range plan.Invalidos {
			invalidos = append(invalidos, x.LegacyID)
		}
		for _, c := range e.Clientes {
			if !c.Activo {
				inactivos = append(inactivos, c.LegacyID)
			}
		}
		if !slices.Equal(borrados, []int64{2, 3, 5, 6, 9, 11}) || !slices.Equal(invalidos, []int64{7, 16, 17, 22, 24}) ||
			!slices.Equal(inactivos, []int64{7, 16, 17, 22, 24, 32, 35}) {
			t.Errorf("borrados %v, inválidos %v, inactivos %v", borrados, invalidos, inactivos)
		}
		if len(plan.Empresas[2].Bloqueos) != 1 {
			t.Errorf("empresa 9102 sin bloqueo: %+v", plan.Empresas[2])
		}
	})

	// (4) "Clientes varios" de la empresa 1 ya existe (EmpresaRegistrada).
	varios := uuid.Must(uuid.NewV7())
	ejecutar(t1, `INSERT INTO clientes (id, tenant_id, tipo_documento, numero_documento, nombre, condicion_sunat, es_clientes_varios)
VALUES ($1, $2, '0', '-', 'Clientes varios', 'NO_APLICA', true)`, varios, t1)
	r1, err := clientes.Cargar(ctx, idp, destino, snaps, plan)
	if err != nil || len(r1.Fallos) != 1 || r1.Fallos[0].Que != "empresa 9102" {
		t.Fatalf("carga: %v %+v", err, r1.Fallos)
	}
	if r1.BD != (clientes.Cambios{Creados: 30, VariosCreados: 1, VariosEnlazados: 1}) || r1.SnapshotsEncolados != 2 {
		t.Errorf("primera carga = %+v", r1)
	}
	if len(r1.Mapa.Clientes) != 31 || r1.Mapa.ClientesVarios[1] != varios.String() || r1.Mapa.ClientesVarios[9101] == "" {
		t.Errorf("mapa: %d clientes, varios %v", len(r1.Mapa.Clientes), r1.Mapa.ClientesVarios)
	}
	if n := len(foto(tR)); n != 0 {
		t.Errorf("la empresa bloqueada tiene %d filas", n)
	}
	plan.Empresas = plan.Empresas[:2] // sin la bloqueada, para el resto
	plan.Conteo.Leidas, plan.Conteo.Migradas = plan.Conteo.Leidas-2, plan.Conteo.Migradas-2

	// (5)
	antes := foto(t1, tS)
	r2, err := clientes.Cargar(ctx, idp, destino, snaps, plan)
	if err != nil || len(r2.Fallos) != 0 || r2.BD.Total() != 0 {
		t.Fatalf("reejecución: %v %+v", err, r2)
	}
	if !slices.Equal(antes, foto(t1, tS)) || !slices.Equal(r1.Mapa.Clientes, r2.Mapa.Clientes) {
		t.Error("la reejecución cambió la BD o el mapa")
	}

	// (6)
	verde := func(t *testing.T) {
		t.Helper()
		v, err := clientes.Verificar(ctx, idp, destino, plan)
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

	// (7)
	t.Run("RLS, contacto y condición", func(t *testing.T) {
		var total, ajenos, pendientes, conCredito int
		var direccion, condDNI, condRUC, numRUC string
		var correos []string
		if err := enTenant(tS, `SELECT count(*), count(*) FILTER (WHERE tenant_id <> $1), count(*) FILTER (WHERE condicion_consultar_en IS NOT NULL),
       count(*) FILTER (WHERE linea_credito <> 0 OR credito_bloqueado),
       max(direccion) FILTER (WHERE legacy_id = 9101), max(condicion_sunat) FILTER (WHERE legacy_id = 9101),
       max(condicion_sunat) FILTER (WHERE legacy_id = 9102), max(numero_documento) FILTER (WHERE legacy_id = 9102),
       (SELECT correos FROM clientes WHERE legacy_id = 9101) FROM clientes`,
			[]any{&total, &ajenos, &pendientes, &conCredito, &direccion, &condDNI, &condRUC, &numRUC, &correos}, tS); err != nil {
			t.Fatal(err)
		}
		if total != 3 || ajenos != 0 || pendientes != 1 || conCredito != 0 || direccion != "Av. Ñandú 1" || condDNI != "NO_APLICA" ||
			condRUC != "DESCONOCIDO" || numRUC != "20100047218" || !slices.Equal(correos, []string{"uno@ejemplo.test"}) {
			t.Errorf("total %d ajenos %d pendientes %d crédito %d %q %s %s %s %v", total, ajenos, pendientes, conCredito, direccion, condDNI, condRUC, numRUC, correos)
		}
		var version int
		var actor *string
		if err := enTenant(t1, `SELECT version, actualizado_por FROM clientes WHERE es_clientes_varios AND legacy_id = 33`, []any{&version, &actor}); err != nil || version != 1 || actor != nil {
			t.Errorf("Clientes varios existente: %v versión %d actor %v", err, version, actor)
		}
	})

	// (8) El trabajador consultó el RUC 9102; un usuario editó varios clientes.
	t.Run("reejecución sobre datos editados", func(t *testing.T) {
		ejecutar(tS, `UPDATE clientes SET condicion_sunat = 'HABIDO', estado_contribuyente = 'ACTIVO', condicion_consultada_en = now(),
       condicion_fuente = 'API', condicion_consultar_en = NULL, version = version + 1 WHERE legacy_id = 9102`)
		intacto := foto(tS)
		if r, err := clientes.Cargar(ctx, idp, destino, snaps, plan); err != nil || r.BD.Total() != 0 || !slices.Equal(intacto, foto(tS)) {
			t.Fatalf("la condición consultada no es un cambio: %v %+v", err, r)
		}
		ejecutar(tS, `UPDATE clientes SET nombre = 'Editado', ubigeo = '150101', linea_credito = 500, version = version + 1 WHERE legacy_id = 9102`)
		// 19 y 20 se intercambian el documento; al 16 se le corrige el RUC y se activa.
		ejecutar(t1, `UPDATE clientes SET numero_documento = 'x' WHERE legacy_id = 19`)
		ejecutar(t1, `UPDATE clientes SET numero_documento = '12345678' WHERE legacy_id = 20`)
		ejecutar(t1, `UPDATE clientes SET numero_documento = '12365487' WHERE legacy_id = 19`)
		ejecutar(t1, `UPDATE clientes SET numero_documento = '20100053455', activo = true, condicion_sunat = 'HABIDO', condicion_consultada_en = now(),
       condicion_fuente = 'API', condicion_consultar_en = NULL WHERE legacy_id = 16`)
		if v, err := clientes.Verificar(ctx, idp, destino, plan); err != nil || v.OK {
			t.Fatalf("la verificación debe detectar lo editado: %v %v", err, v.OK)
		}
		r, err := clientes.Cargar(ctx, idp, destino, snaps, plan)
		if err != nil || len(r.Fallos) != 0 || r.BD != (clientes.Cambios{Actualizados: 4}) {
			t.Fatalf("reejecución: %v %+v", err, r)
		}
		var nombre, ubigeo, linea, condicion, cond16 string
		var version int
		if err := enTenant(tS, `SELECT nombre, ubigeo, linea_credito::text, condicion_sunat, version FROM clientes WHERE legacy_id = 9102`,
			[]any{&nombre, &ubigeo, &linea, &condicion, &version}); err != nil {
			t.Fatal(err)
		}
		if nombre != "Sintético RUC" || ubigeo != "150101" || linea != "500.00" || condicion != "HABIDO" || version != 4 {
			t.Errorf("9102: %s %s %s %s v%d", nombre, ubigeo, linea, condicion, version)
		}
		// Cambió de documento: la condición del 16 se reinicia y queda pendiente.
		var pendiente bool
		if err := enTenant(t1, `SELECT condicion_sunat, condicion_consultar_en IS NOT NULL AND condicion_consultada_en IS NULL FROM clientes WHERE legacy_id = 16`,
			[]any{&cond16, &pendiente}); err != nil || cond16 != "DESCONOCIDO" || !pendiente {
			t.Errorf("16: %v %s pendiente %v", err, cond16, pendiente)
		}
		verde(t)
		if r, err := clientes.Cargar(ctx, idp, destino, snaps, plan); err != nil || r.BD.Total() != 0 {
			t.Errorf("la siguiente corrida no debe cambiar nada: %v %+v", err, r.BD)
		}
	})

	// (9) Un cliente creado en la v2 ya tiene el documento: no se carga nada de esa empresa.
	t.Run("documento ya usado en la v2", func(t *testing.T) {
		ejecutar(tS, `UPDATE clientes SET nombre = 'Otra edición' WHERE legacy_id = 9102`)
		ejecutar(tS, `UPDATE clientes SET legacy_id = NULL WHERE legacy_id = 9101`)
		intacto := foto(tS)
		r, err := clientes.Cargar(ctx, idp, destino, snaps, plan)
		if err != nil || len(r.Fallos) != 1 || r.Fallos[0].Que != "empresa 9101" || !strings.Contains(r.Fallos[0].Motivo, "cliente 9101") ||
			strings.Contains(r.Fallos[0].Motivo, "48951254") {
			t.Fatalf("%v %+v", err, r.Fallos)
		}
		if !slices.Equal(intacto, foto(tS)) {
			t.Error("escribió en la empresa en conflicto")
		}
		ejecutar(tS, `UPDATE clientes SET legacy_id = 9101 WHERE numero_documento = '48951254'`)
	})

	// (10) clientes-vaciar (rol _owner): sin --si no borra; no toca un tenant sin filas migradas.
	t.Run("vaciar y recargar", func(t *testing.T) {
		ajeno := uuid.Must(uuid.NewV7())
		ejecutar(ajeno, `INSERT INTO clientes (id, tenant_id, tipo_documento, numero_documento, nombre, condicion_sunat)
VALUES (gen_random_uuid(), $1, '1', '11111111', 'Propio', 'NO_APLICA')`, ajeno)
		if ts, err := clientes.Vaciar(ctx, owner, uuid.Nil, false); err != nil || len(ts) != 2 || ts[0].Filas != 0 {
			t.Fatalf("listar: %v %+v", err, ts)
		}
		if ts, err := clientes.Vaciar(ctx, owner, tS, true); err != nil || len(ts) != 1 || ts[0].Filas == 0 || len(foto(t1)) != 29 {
			t.Fatalf("vaciar uno: %v %+v", err, ts)
		}
		if _, err := clientes.Vaciar(ctx, owner, uuid.Nil, true); err != nil {
			t.Fatal(err)
		}
		if a, b, c := len(foto(t1)), len(foto(tS)), len(foto(ajeno)); a != 0 || b != 0 || c != 1 {
			t.Errorf("tras vaciar: empresa 1 %d, sintética %d, ajeno %d filas", a, b, c)
		}
		if r, err := clientes.Cargar(ctx, idp, destino, snaps, plan); err != nil || len(r.Fallos) != 0 || r.BD != (clientes.Cambios{Creados: 30, VariosCreados: 2}) {
			t.Fatalf("recarga: %v %+v", err, r)
		}
		verde(t)
	})
}
