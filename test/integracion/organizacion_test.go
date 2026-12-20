//go:build integracion

// Integración del módulo organizacion (03-organizacion T10): MySQL de prueba
// (mysql-prueba; nunca el del host) → PostgreSQL de Organización en
// Testcontainers (migraciones de ../organizacion, roles de la plataforma) +
// Keycloak del compose con svc-migracion. Corre después de TestIdentidad
// (mismo binario, orden de archivos), que deja cargados los usuarios reales.
//
// Orden: (1) el usuario de solo lectura ejecuta las consultas fijas y no lee
// otra columna (1143); (2) preparación SINTÉTICA en la copia (ids 9101+):
// empresa sin usuarios, almacenes excluidos por cada motivo; (3) plan con
// exclusiones y motivos; (4) carga real; (5) reejecución sin cambios y el
// mismo estado de la BD; (6) verificación en verde; (7) RLS y auditoría;
// (8) un cambio hecho en la v2 vuelve al legado salvo el código SUNAT (R174);
// (9) limpieza de lo sintético (MySQL y la organización 9101 del IdP).
package integracion

import (
	"context"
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
	"github.com/sygns13/sisventas-v2-libs-go/peru"
	"github.com/sygns13/sisventas-v2-libs-go/tenant"
	"github.com/sygns13/sisventas-v2-libs-go/testkit"

	"github.com/sygns13/sisventas-v2-migracion-datos/internal/identidad"
	"github.com/sygns13/sisventas-v2-migracion-datos/internal/legado"
	"github.com/sygns13/sisventas-v2-migracion-datos/internal/organizacion"
)

// Preparación SINTÉTICA de 03 T10 (ids 9101+, solo en la copia).
func preparacionOrg(ruc string) string {
	return fmt.Sprintf(`
INSERT INTO distritos (id, nombre, provincia_id, codigo, activo, borrado) VALUES (9101, 'DISTRITO SINTETICO T10', 1, '99', 1, 0);
INSERT INTO empresas (id, ruc, razonsocial, direccion, activo, borrado, distrito_id) VALUES
 (9101, '%s', 'Empresa Sintética T10 S.A.C.', 'Av. Sintética 1', 1, 0, 85);
INSERT INTO almacens (id, nombre, direccion, empresa_id, activo, borrado, distrito_id, codigo) VALUES
 (9101, 'Sintético ubigeo raro', 'x', 1, 1, 0, 9101, 's1'),
 (9102, 'Sintético sin empresa', 'x', NULL, 1, 0, 85, 's2'),
 (9103, 'Principal sintética', 'Av. Sintética 1', 9101, 1, 0, 85, 's3'),
 (9104, 'Sintético borrado', 'x', 1, 1, 1, 85, 's4');
`, ruc)
}

const limpiezaOrgSQL = `
DELETE FROM almacens WHERE id > 9100;
DELETE FROM empresas WHERE id > 9100;
DELETE FROM distritos WHERE id > 9100;
`

// snapsBD: doble del gRPC SolicitarSnapshots: encola en el outbox del tenant
// un evento del mismo tipo, como el servicio (el payload real lo arma
// organizacion; aquí solo importa que exista, ADR-015 §7).
type snapsBD struct{ pool *pgxpool.Pool }

func (s snapsBD) Solicitar(ctx context.Context, tenants []string) (int, error) {
	for _, t := range tenants {
		tid, err := uuid.Parse(t)
		if err != nil {
			return 0, err
		}
		id, _ := uuid.NewV7()
		if err := datos.InTenantTx(tenant.With(ctx, tid), s.pool, func(tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `INSERT INTO outbox (id, tenant_id, subject, tipo, payload) VALUES ($1, $2, $3, $4, '{}')`,
				id, tid, "sv.organizacion.organizacion-snapshot.v1", organizacion.TipoSnapshot)
			return err
		}); err != nil {
			return 0, err
		}
	}
	return len(tenants), nil
}

// fotoBD: estado comparable de las tablas cargadas (sin marcas de tiempo).
func fotoBD(t *testing.T, ctx context.Context, plat *pgxpool.Pool) []string {
	t.Helper()
	var out []string
	for _, q := range []string{
		`SELECT id::text || ruc || razon_social || coalesce(nombre_comercial,'') || direccion_fiscal || ubigeo || estado ||
		        coalesce(kc_org_id,'') || legacy_id || version || version_modulos FROM empresas`,
		`SELECT tenant_id::text || id || nombre || codigo || codigo_sunat || direccion || ubigeo || activo || hereda_domicilio_fiscal ||
		        legacy_id || version FROM establecimientos`,
		`SELECT tenant_id::text || codigo_tributo || nombre || porcentaje || vigente_desde || predeterminada FROM tasas_impuesto`,
		`SELECT tenant_id::text || modulo || habilitado FROM modulos_empresa`,
		`SELECT tenant_id::text || impresion_copias || impresion_vista_previa || impresion_formato || mfa_obligatorio_admins || version
		 FROM preferencias_empresa`,
		`SELECT tenant_id::text || id || email || nombres || apellidos || coalesce(tipo_documento,'') || coalesce(numero_documento,'') ||
		        array_to_string(roles, ',') || todos_establecimientos || estado || legacy_id || version FROM usuarios_empresa`,
		`SELECT tenant_id::text || usuario_id || establecimiento_id FROM usuario_establecimientos`,
	} {
		rows, err := plat.Query(ctx, q)
		if err != nil {
			t.Fatalf("%s: %v", q, err)
		}
		for rows.Next() {
			var s string
			if err := rows.Scan(&s); err != nil {
				t.Fatal(err)
			}
			out = append(out, s)
		}
		rows.Close()
	}
	slices.Sort(out)
	return out
}

func TestOrganizacion(t *testing.T) {
	dsnAdmin := entorno(t, "SV_MIG_MYSQL_DSN_ADMIN")
	dsnLectura := entorno(t, "SV_MIG_MYSQL_DSN")
	if !strings.Contains(dsnAdmin, "@tcp(mysql-prueba:") || !strings.Contains(dsnLectura, "@tcp(mysql-prueba:") {
		t.Fatal("los DSN deben apuntar a mysql-prueba")
	}
	migraciones := entorno(t, "SV_MIG_ORG_MIGRACIONES")
	ctx, cancel := context.WithTimeout(t.Context(), 6*time.Minute)
	defer cancel()
	mc, err := mysql.ParseDSN(dsnLectura)
	if err != nil {
		t.Fatal(err)
	}
	mc.ParseTime = true
	lectura := abrir(t, mc.FormatDSN())
	admin := abrir(t, dsnAdmin)
	idp := cliente(t)

	// (1) Solo SELECT por columna: las consultas fijas funcionan; otra columna no.
	t.Run("usuario de solo lectura", func(t *testing.T) {
		for _, q := range []string{"SELECT a.user_id FROM almacens a LIMIT 1", "SELECT c.nombre FROM configs c LIMIT 1",
			"SELECT v.total FROM ventas v LIMIT 1", "SELECT u.password FROM users u LIMIT 1"} {
			var x any
			if err := lectura.QueryRowContext(ctx, q).Scan(&x); err == nil || !strings.Contains(err.Error(), "1143") {
				t.Errorf("%s: err = %v (se esperaba 1143)", q, err)
			}
		}
		if _, err := lectura.ExecContext(ctx, "UPDATE configs SET valor = valor WHERE id = 'igv_peru'"); err == nil {
			t.Error("el usuario de lectura pudo escribir")
		}
		if _, err := legado.LeerOrganizacion(ctx, lectura); err != nil {
			t.Fatalf("las consultas fijas leen alguna columna no permitida: %v", err)
		}
	})

	// (2) Preparación sintética (sin restos de una corrida anterior en el IdP).
	limpiarIdP(t, ctx, idp, true)
	rucSint := "2099999910" + string(peru.DigitoVerificadorRUC("2099999910"))
	if _, err := admin.ExecContext(ctx, limpiezaOrgSQL+preparacionOrg(rucSint)); err != nil {
		t.Fatalf("preparación: %v", err)
	}
	t.Cleanup(func() {
		lctx, c := context.WithTimeout(context.Background(), time.Minute)
		defer c()
		limpiarIdP(t, lctx, idp, true) // la organización de la empresa 9101
		if _, err := admin.ExecContext(lctx, limpiezaOrgSQL); err != nil {
			t.Errorf("limpieza SQL: %v", err)
		}
	})

	// Identidad al día (idempotente: TestIdentidad ya cargó los usuarios reales).
	d, err := legado.LeerOrganizacion(ctx, lectura)
	if err != nil {
		t.Fatal(err)
	}
	if r, err := identidad.Cargar(ctx, idp, identidad.Planificar(d.Identidad), identidad.Opciones{ClavePrueba: entorno(t, "SV_MIG_CLAVE_PRUEBA")}); err != nil || len(r.Fallos) != 0 {
		t.Fatalf("identidad: %v %+v", err, r.Fallos)
	}

	// PostgreSQL de Organización en Testcontainers.
	pg, err := testkit.IniciarPostgres(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = pg.Terminar(context.Background()) })
	bd := pg.BDConPlataforma(t)
	bd.Migrar(t, os.DirFS(migraciones))
	app := testkit.Pool(t, bd.App)
	// _plataforma (BYPASSRLS, como orgctl): ve todos los tenants para comparar la BD (el owner está bajo FORCE RLS).
	plat := testkit.Pool(t, bd.Plataforma)
	destino := &organizacion.Destino{Pool: app}
	cat, err := destino.Catalogo(ctx)
	if err != nil {
		t.Fatal(err)
	}

	// (3) Plan: la empresa real y la sintética; exclusiones con su motivo.
	plan := organizacion.Planificar(d, cat, time.Now().UTC())
	t.Run("plan", func(t *testing.T) {
		if len(plan.Empresas) != 2 {
			t.Fatalf("empresas = %d", len(plan.Empresas))
		}
		e1 := plan.Empresas[0]
		if e1.LegacyID != 1 || e1.Ubigeo != "020101" || e1.RUC != "10473316400" || len(e1.Usuarios) != 4 {
			t.Errorf("empresa 1: ubigeo %s, usuarios %d", e1.Ubigeo, len(e1.Usuarios))
		}
		// 14 almacenes vivos del snapshot (borrado != 1); 0000 = almacén 1, Sede Principal (R172).
		if len(e1.Establecimientos) != 14 || e1.Establecimientos[0].LegacyID != 1 || e1.Establecimientos[0].CodigoSunat != "0000" ||
			e1.Establecimientos[0].Activo {
			t.Errorf("establecimientos de la empresa 1: %d, primero %+v", len(e1.Establecimientos), e1.Establecimientos[0])
		}
		if e1.Tasa.Porcentaje != "18.00" || e1.Modulos.Caja || !e1.Modulos.FacturacionElectronica || e1.Preferencias.Copias != 2 {
			t.Errorf("configuración: %+v %+v %+v", e1.Tasa, e1.Modulos, e1.Preferencias)
		}
		motivos := map[string]string{}
		for _, x := range plan.Excluidos {
			motivos[x.Tabla+" "+x.LegacyID] = x.Motivo
		}
		for k, m := range map[string]string{
			"almacens 9101": organizacion.MotivoUbigeo, "almacens 9102": organizacion.MotivoSinEmpresa,
			"almacens 9104": organizacion.MotivoBorrado, "datos_users 1": organizacion.MotivoSinEmpresa,
			"configs change_pen_usd@0": organizacion.MotivoNoSeMigra,
		} {
			if motivos[k] != m {
				t.Errorf("%s: %q, quiero %q", k, motivos[k], m)
			}
		}
	})

	snaps := snapsBD{pool: app}
	// (4) Carga real.
	r1, err := organizacion.Cargar(ctx, idp, destino, snaps, plan, organizacion.Opciones{})
	if err != nil || len(r1.Fallos) != 0 {
		t.Fatalf("carga: %v %+v", err, r1.Fallos)
	}
	if r1.BD.EmpresasCreadas != 2 || r1.BD.EstablecimientosCreados != 15 || r1.BD.UsuariosCreados != 4 || r1.BD.TasasCreadas != 2 ||
		r1.OrganizacionesCreadas != 1 || r1.SnapshotsEncolados != 2 {
		t.Errorf("primera carga = %+v", r1)
	}
	foto1 := fotoBD(t, ctx, plat)
	if len(foto1) < 2+15+2+10+2+4 {
		t.Fatalf("foto de la BD incompleta: %d filas", len(foto1))
	}

	// (5) Reejecución: sin cambios y el mismo estado.
	r2, err := organizacion.Cargar(ctx, idp, destino, snaps, plan, organizacion.Opciones{})
	if err != nil || len(r2.Fallos) != 0 || r2.Cambios() != 0 {
		t.Fatalf("reejecución: err=%v cambios=%d %+v", err, r2.Cambios(), r2)
	}
	if foto2 := fotoBD(t, ctx, plat); !slices.Equal(foto1, foto2) {
		t.Error("la reejecución cambió la BD")
	}

	// (6) Verificación.
	v, err := organizacion.Verificar(ctx, idp, destino, plan)
	if err != nil {
		t.Fatal(err)
	}
	if !v.OK {
		for _, c := range v.Chequeos {
			t.Logf("%v %s %v", c.OK, c.Nombre, c.Detalle)
		}
		t.Fatal("verificación en rojo")
	}

	tenant1 := uuid.MustParse(r1.Mapa.Empresas[0].TenantID)
	tenantS := uuid.MustParse(r1.Mapa.Empresas[1].TenantID)

	// (7) RLS: cada tenant ve solo lo suyo; auditoría de la carga.
	t.Run("RLS y auditoría", func(t *testing.T) {
		st, err := destino.Estado(ctx, tenantS)
		if err != nil || len(st.Establecimientos) != 1 || len(st.Usuarios) != 0 || !st.Establecimientos[9103] {
			t.Errorf("tenant sintético: %+v %v", st, err)
		}
		var n int
		if err := datos.InTenantTx(tenant.With(ctx, tenantS), app, func(tx pgx.Tx) error {
			return tx.QueryRow(ctx, `SELECT count(*) FROM establecimientos WHERE tenant_id = $1`, tenant1).Scan(&n)
		}); err != nil || n != 0 {
			t.Errorf("el tenant sintético ve %d establecimientos del tenant 1 (%v)", n, err)
		}
		if err := plat.QueryRow(ctx, `SELECT count(*) FROM auditoria_configuracion WHERE actor = $1`, organizacion.ActorMigracion).Scan(&n); err != nil || n == 0 {
			t.Errorf("auditoría: %d %v", n, err)
		}
		var cod string
		if err := plat.QueryRow(ctx, `SELECT codigo_sunat FROM establecimientos WHERE tenant_id = $1 AND legacy_id = 9103`, tenantS).Scan(&cod); err != nil || cod != "0000" {
			t.Errorf("principal sintética: %q %v", cod, err)
		}
	})

	// (8) Un cambio en la v2: nombre vuelve al legado; código SUNAT editado se conserva (R174).
	t.Run("reejecución sobre datos editados", func(t *testing.T) {
		if _, err := plat.Exec(ctx, `UPDATE establecimientos SET nombre = 'Editado en v2', codigo_sunat = '0123'
WHERE tenant_id = $1 AND legacy_id = 2`, tenant1); err != nil {
			t.Fatal(err)
		}
		r3, err := organizacion.Cargar(ctx, idp, destino, snaps, plan, organizacion.Opciones{})
		if err != nil || len(r3.Fallos) != 0 || r3.BD.EstablecimientosActualizados != 1 || r3.Cambios() != 1 {
			t.Fatalf("reejecución: %v %+v", err, r3)
		}
		var nombre, cod string
		if err := plat.QueryRow(ctx, `SELECT nombre, codigo_sunat FROM establecimientos WHERE tenant_id = $1 AND legacy_id = 2`, tenant1).
			Scan(&nombre, &cod); err != nil || nombre == "Editado en v2" || cod != "0123" {
			t.Errorf("nombre %q, código SUNAT %q (%v)", nombre, cod, err)
		}
		if v, err := organizacion.Verificar(ctx, idp, destino, plan); err != nil || !v.OK {
			t.Errorf("verificación tras la reejecución: %v %+v", err, v)
		}
	})

	// (9) organizacion-vaciar (rol _owner): sin --si no borra; con --si solo las empresas con legacy_id (la empresa 1 se
	// hace pasar por una de orgctl quitándole el legacy_id); la siguiente carga la vuelve a crear.
	t.Run("vaciar empresas migradas", func(t *testing.T) {
		owner := testkit.Pool(t, bd.Owner)
		if es, err := organizacion.Vaciar(ctx, owner, 0, false); err != nil || len(es) != 2 {
			t.Fatalf("listar: %v %+v", err, es)
		}
		if _, err := plat.Exec(ctx, `UPDATE empresas SET legacy_id = NULL WHERE id = $1`, tenant1); err != nil {
			t.Fatal(err)
		}
		es, err := organizacion.Vaciar(ctx, owner, 0, true)
		if err != nil || len(es) != 1 || es[0].LegacyID != 9101 || es[0].Filas == 0 {
			t.Fatalf("vaciar: %v %+v", err, es)
		}
		if err := pgx.BeginFunc(ctx, owner, func(tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, "SELECT set_config('app.tenant_id', $1, true)", tenantS.String()); err != nil {
				return err
			}
			for _, tb := range organizacion.TablasTenant {
				var n int
				if err := tx.QueryRow(ctx, "SELECT count(*) FROM "+tb+" WHERE tenant_id = $1", tenantS).Scan(&n); err != nil || n != 0 {
					t.Errorf("%s: %d filas de la sintética (%v)", tb, n, err)
				}
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		var n int
		if err := plat.QueryRow(ctx, `SELECT count(*) FROM establecimientos WHERE tenant_id = $1`, tenant1).Scan(&n); err != nil || n != 14 {
			t.Errorf("empresa sin legacy_id tocada: %d establecimientos (%v)", n, err)
		}
		if _, err := plat.Exec(ctx, `UPDATE empresas SET legacy_id = 1 WHERE id = $1`, tenant1); err != nil {
			t.Fatal(err)
		}
		r4, err := organizacion.Cargar(ctx, idp, destino, snaps, plan, organizacion.Opciones{})
		if err != nil || len(r4.Fallos) != 0 || r4.BD.EmpresasCreadas != 1 || r4.BD.EstablecimientosCreados != 1 {
			t.Fatalf("recarga: %v %+v", err, r4)
		}
		if v, err := organizacion.Verificar(ctx, idp, destino, plan); err != nil || !v.OK {
			t.Errorf("verificación tras la recarga: %v %+v", err, v)
		}
	})
}
