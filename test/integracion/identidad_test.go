//go:build integracion

// Integración del módulo identidad (02-identidad T7): MySQL de prueba
// (mysql-prueba, snapshot de legado-ref; nunca el MySQL del host) + Keycloak
// del compose con la cuenta svc-migracion. La corre `task test:integracion`
// dentro del contenedor `pruebas` de compose.migracion.yaml.
//
// Orden: (1) el usuario de solo lectura no puede leer credenciales y las
// consultas fijas funcionan con él; (2) dry-run del snapshot: los 6 usuarios;
// (3) preparación SINTÉTICA en la copia (ids 9001+, @ejemplo.test): duplicado
// entre empresas, excluidos por cada motivo, inactivo, tipo 2; (4) se borra
// del IdP todo lo que trae legacy_user_id/legacy_empresa_id; (5) carga real,
// (6) reejecución sin cambios, (7) verificación en el IdP y login real con la
// clave de prueba; (8) limpieza de lo sintético (quedan los 6 usuarios reales
// y su organización: el estado local esperado tras T7).
package integracion

import (
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	_ "github.com/go-sql-driver/mysql"

	"github.com/sygns13/sisventas-v2-libs-go/auth"
	"github.com/sygns13/sisventas-v2-libs-go/auth/testkit/kc"
	"github.com/sygns13/sisventas-v2-libs-go/httpx"

	"github.com/sygns13/sisventas-v2-migracion-datos/internal/identidad"
	"github.com/sygns13/sisventas-v2-migracion-datos/internal/kcadmin"
	"github.com/sygns13/sisventas-v2-migracion-datos/internal/legado"
)

const minSintetico = 9000 // ids de la preparación (usuarios y empresa)

// Preparación SINTÉTICA, solo en la copia mysql-prueba (R117: igual que los
// escenarios de caracterización). Sin USE, GRANT, usuarios ni bases.
const preparacion = `
INSERT INTO empresas (id, ruc, razonsocial, activo, borrado) VALUES (9001, '20999999991', 'Empresa Sintética T7 S.A.C.', 1, 0);
INSERT INTO users (id, name, email, tipo_user_id, empresa_id, activo, borrado) VALUES
 (9001, 'sv-dup-a', 'dup@ejemplo.test', 7, 1, 1, 0),
 (9002, 'sv-dup-b', 'DUP@ejemplo.test', 8, 9001, 1, 0),
 (9003, 'sv-borrado', 'borrado@ejemplo.test', 7, 1, 1, 1),
 (9004, 'sv-tipo4', 'tipo4@ejemplo.test', 4, 1, 1, 0),
 (9005, 'sv-sin-email', '', 7, 1, 1, 0),
 (9006, 'sv-cajero-sin-emp', 'cajero-sin-emp@ejemplo.test', 8, NULL, 1, 0),
 (9007, 'sv-inactivo', 'inactivo@ejemplo.test', 7, 9001, 0, 0),
 (9008, 'sv-tipo2', 'tipo2@ejemplo.test', 2, NULL, 1, 0);
INSERT INTO datos_users (nombres, apellido_paterno, apellido_materno, user_id, empresa_id, activo, borrado) VALUES
 ('Sintético', 'Paterno', 'Materno', 9002, 9001, 1, 0);
`

const limpiezaSQL = `
DELETE FROM datos_users WHERE user_id > 9000;
DELETE FROM users WHERE id > 9000;
DELETE FROM empresas WHERE id > 9000;
`

func entorno(t *testing.T, k string) string {
	t.Helper()
	v := os.Getenv(k)
	if v == "" {
		t.Skipf("falta %s (correr con task test:integracion)", k)
	}
	return v
}

func abrir(t *testing.T, dsn string) *sql.DB {
	t.Helper()
	db, err := sql.Open("mysql", dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func cliente(t *testing.T) *kcadmin.Cliente {
	t.Helper()
	ts, err := auth.NuevoTokenSource(auth.ConfigServicio{
		TokenURL: entorno(t, "SV_IDP_TOKEN_URL"), ClientID: entorno(t, "SV_IDP_CLIENT_ID"),
		ClientSecret: entorno(t, "SV_IDP_CLIENT_SECRET"), Margen: 60 * time.Second, Timeout: 10 * time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	cli := httpx.NewClient(15 * time.Second)
	cli.Transport = auth.Transport(ts, cli.Transport)
	return kcadmin.Nuevo(entorno(t, "SV_MIG_IDP_ADMIN_URL"), cli)
}

func TestIdentidad(t *testing.T) {
	dsnAdmin := entorno(t, "SV_MIG_MYSQL_DSN_ADMIN")
	// Nunca el MySQL del host: solo la copia del compose (R117, ADR-016)
	if !strings.Contains(dsnAdmin, "@tcp(mysql-prueba:") || !strings.Contains(entorno(t, "SV_MIG_MYSQL_DSN"), "@tcp(mysql-prueba:") {
		t.Fatal("los DSN deben apuntar a mysql-prueba")
	}
	clave := entorno(t, "SV_MIG_CLAVE_PRUEBA")
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Minute)
	defer cancel()
	lectura := abrir(t, entorno(t, "SV_MIG_MYSQL_DSN"))
	admin := abrir(t, dsnAdmin)
	idp := cliente(t)

	// (1) Sin credenciales: el usuario de lectura no ve las columnas prohibidas; las consultas fijas sí funcionan
	t.Run("sin columnas de credenciales", func(t *testing.T) {
		for _, c := range legado.ColumnasProhibidas {
			var x sql.NullString
			err := lectura.QueryRowContext(ctx, "SELECT "+c+" FROM users LIMIT 1").Scan(&x)
			if err == nil || !strings.Contains(err.Error(), "1143") { // ER_COLUMNACCESS_DENIED_ERROR
				t.Errorf("SELECT %s con el usuario de lectura: err = %v (se esperaba 1143)", c, err)
			}
		}
		if _, err := legado.Leer(ctx, lectura); err != nil {
			t.Fatalf("las consultas fijas leen alguna columna no permitida: %v", err)
		}
	})

	// (2) Dry-run del snapshot: los 6 usuarios de la BD local
	t.Run("dry-run del snapshot", func(t *testing.T) {
		d, err := legado.Leer(ctx, lectura)
		if err != nil {
			t.Fatal(err)
		}
		r := identidad.Planificar(d).Resumen()
		want := map[string]int{"usuarios_leidos": 6, "usuarios_a_cargar": 6, "platform_admin": 2, "usuarios_de_empresa": 4,
			"excluidos": 0, "emails_duplicados": 0, "organizaciones": 1}
		for k, v := range want {
			if r[k] != v {
				t.Errorf("%s = %d, quiero %d (resumen %v)", k, r[k], v, r)
			}
		}
	})

	// (3) Preparación sintética en la copia
	if _, err := admin.ExecContext(ctx, limpiezaSQL+preparacion); err != nil {
		t.Fatalf("preparación: %v", err)
	}
	t.Cleanup(func() {
		lctx, c := context.WithTimeout(context.Background(), time.Minute)
		defer c()
		limpiarIdP(t, lctx, idp, true)
		if _, err := admin.ExecContext(lctx, limpiezaSQL); err != nil {
			t.Errorf("limpieza SQL: %v", err)
		}
	})
	d, err := legado.Leer(ctx, lectura)
	if err != nil {
		t.Fatal(err)
	}
	plan := identidad.Planificar(d)
	t.Run("dry-run con la preparación", func(t *testing.T) {
		motivos := map[int64]string{}
		for _, x := range plan.Excluidos {
			motivos[x.LegacyUserID] = x.Motivo
		}
		want := map[int64]string{9003: identidad.MotivoBorrado, 9004: identidad.MotivoRolSinMapeo,
			9005: identidad.MotivoSinEmail, 9006: identidad.MotivoSinEmpresa}
		if len(motivos) != len(want) {
			t.Errorf("excluidos = %v", motivos)
		}
		for id, m := range want {
			if motivos[id] != m {
				t.Errorf("excluido %d: %q, quiero %q", id, motivos[id], m)
			}
		}
		if len(plan.Duplicados) != 1 || plan.Duplicados[0].Email != "dup@ejemplo.test" || plan.Duplicados[0].Resultado != "fusionado" {
			t.Errorf("duplicados = %+v", plan.Duplicados)
		}
		if len(plan.Usuarios) != 9 || len(plan.Empresas) != 2 {
			t.Errorf("a cargar = %d, organizaciones = %d", len(plan.Usuarios), len(plan.Empresas))
		}
	})

	// (4) IdP sin restos de corridas anteriores
	limpiarIdP(t, ctx, idp, false)

	// (5) Carga real
	r1, err := identidad.Cargar(ctx, idp, plan, identidad.Opciones{ClavePrueba: clave})
	if err != nil || len(r1.Fallos) != 0 {
		t.Fatalf("carga: %v %+v", err, r1.Fallos)
	}
	if r1.OrganizacionesCreadas != 2 || r1.UsuariosCreados != 9 || r1.PlatformAdminAsignados != 3 {
		t.Errorf("primera carga = %+v", r1)
	}
	if len(r1.Mapa.Usuarios) != 10 || len(r1.Mapa.Empresas) != 2 {
		t.Errorf("mapa = %+v", r1.Mapa)
	}

	// (6) Reejecución: nada cambia
	r2, err := identidad.Cargar(ctx, idp, plan, identidad.Opciones{ClavePrueba: clave})
	if err != nil || len(r2.Fallos) != 0 || r2.Cambios() != 0 {
		t.Fatalf("reejecución: err=%v cambios=%d %+v", err, r2.Cambios(), r2)
	}
	if !mismoMapa(r1.Mapa, r2.Mapa) {
		t.Error("la reejecución cambió el mapa legacy → sub")
	}
	us, err := idp.ListarUsuarios(ctx)
	if err != nil {
		t.Fatal(err)
	}
	porLegacy := map[string]kcadmin.Usuario{}
	for _, u := range us {
		if v := u.Attributes[identidad.AttrLegacyUser]; len(v) == 1 {
			if _, rep := porLegacy[v[0]]; rep {
				t.Errorf("legacy_user_id %s duplicado en el IdP", v[0])
			}
			porLegacy[v[0]] = u
		}
	}
	if len(porLegacy) != 9 {
		t.Errorf("usuarios con legacy_user_id en el IdP = %d, quiero 9", len(porLegacy))
	}

	// (7) Estado en el IdP
	tenant := map[int64]string{}
	orgID := map[int64]string{}
	for _, e := range r1.Mapa.Empresas {
		tenant[e.LegacyEmpresaID], orgID[e.LegacyEmpresaID] = e.TenantID, e.OrganizacionID
	}
	t.Run("estado en el IdP", func(t *testing.T) {
		dup := porLegacy["9001"]
		orgs, err := idp.OrganizacionesDeUsuario(ctx, dup.ID)
		if err != nil || len(orgs) != 2 {
			t.Errorf("fusionado: organizaciones = %v %v", orgs, err)
		}
		if !enGrupo(t, ctx, idp, orgID[1], "rol-vendedor", dup.ID) || !enGrupo(t, ctx, idp, orgID[9001], "rol-cajero", dup.ID) {
			t.Error("fusionado: roles por empresa (vendedor en 1, cajero en 9001)")
		}
		if enGrupo(t, ctx, idp, orgID[1], "rol-cajero", dup.ID) {
			t.Error("fusionado: cajero en la empresa 1 (roles cruzados)")
		}
		if u := porLegacy["9007"]; u.Enabled {
			t.Error("inactivo habilitado")
		}
		for _, id := range []string{"1", "3", "9008"} {
			u := porLegacy[id]
			roles, _ := idp.RolesRealm(ctx, u.ID)
			orgs, _ := idp.OrganizacionesDeUsuario(ctx, u.ID)
			if !slices.Contains(roles, identidad.PlatformAdmin) || len(orgs) != 0 {
				t.Errorf("legacy %s: roles %v, organizaciones %v (platform-admin sin empresa)", id, roles, orgs)
			}
		}
		u8 := porLegacy["8"]
		if !u8.Enabled || !u8.EmailVerified || len(u8.RequiredActions) != 0 || u8.Username != u8.Email ||
			!slices.Equal(u8.Attributes[identidad.AttrMFA], []string{"false"}) || len(u8.Attributes[identidad.AttrUsernameLeg]) != 1 {
			t.Errorf("usuario 8 = %+v", u8)
		}
		if p := porLegacy["9002"]; p.ID != "" {
			t.Errorf("el duplicado 9002 debía fusionarse en 9001 (legacy canónico = el menor)")
		}
	})

	// Login real (PKCE por el formulario, como el SPA) con la clave de prueba: token con la empresa y el rol
	t.Run("login con la clave de prueba", func(t *testing.T) {
		k := kc.Nuevo(t, entorno(t, "SV_IDP_ISSUER"), nil)
		email := porLegacy["8"].Email
		tok, err := k.NuevaSesion(t).Login(email, clave)
		if err != nil {
			t.Fatalf("login de %s: %v", email, err)
		}
		claims := payload(t, tok)
		// design §2.1: tenant = {tenant_id: {resource_access: {sisventas-api: {roles}}}} con una sola clave (R54)
		var tn map[string]struct {
			ResourceAccess map[string]struct {
				Roles []string `json:"roles"`
			} `json:"resource_access"`
		}
		if err := json.Unmarshal(claims["tenant"], &tn); err != nil || len(tn) != 1 {
			t.Fatalf("claim tenant = %s", claims["tenant"])
		}
		if r, ok := tn[tenant[1]]; !ok || !slices.Equal(r.ResourceAccess["sisventas-api"].Roles, []string{"vendedor"}) {
			t.Errorf("tenant = %s, quiero {%s: [vendedor]}", claims["tenant"], tenant[1])
		}
	})
}

func payload(t *testing.T, tok string) map[string]json.RawMessage {
	t.Helper()
	partes := strings.Split(tok, ".")
	if len(partes) != 3 {
		t.Fatal("token mal formado")
	}
	b, err := decodificarB64(partes[1])
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]json.RawMessage
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	return m
}

func enGrupo(t *testing.T, ctx context.Context, idp *kcadmin.Cliente, org, nombre, usuario string) bool {
	t.Helper()
	gs, err := idp.GruposOrganizacion(ctx, org)
	if err != nil {
		t.Fatal(err)
	}
	for _, g := range gs {
		if g.Name == nombre {
			ms, err := idp.MiembrosGrupo(ctx, org, g.ID)
			if err != nil {
				t.Fatal(err)
			}
			return slices.Contains(ms, usuario)
		}
	}
	return false
}

func mismoMapa(a, b identidad.Mapa) bool {
	clave := func(m identidad.Mapa) []string {
		var s []string
		for _, e := range m.Empresas {
			s = append(s, "e"+strconv.FormatInt(e.LegacyEmpresaID, 10)+e.TenantID+e.OrganizacionID)
		}
		for _, u := range m.Usuarios {
			s = append(s, "u"+strconv.FormatInt(u.LegacyUserID, 10)+u.Sub)
		}
		slices.Sort(s)
		return s
	}
	return slices.Equal(clave(a), clave(b))
}

// limpiarIdP borra los usuarios y organizaciones que trae la migración (con
// legacy_user_id / legacy_empresa_id). soloSinteticos: solo los de la
// preparación (ids > 9000); el resto queda como estado local esperado.
func limpiarIdP(t *testing.T, ctx context.Context, idp *kcadmin.Cliente, soloSinteticos bool) {
	t.Helper()
	borrar := func(attrs map[string][]string, clave string) bool {
		v := attrs[clave]
		if len(v) != 1 {
			return false
		}
		n, err := strconv.ParseInt(v[0], 10, 64)
		return err == nil && (!soloSinteticos || n > minSintetico)
	}
	us, err := idp.ListarUsuarios(ctx)
	if err != nil {
		t.Fatalf("limpieza: %v", err)
	}
	for _, u := range us {
		if borrar(u.Attributes, identidad.AttrLegacyUser) {
			if err := idp.BorrarUsuario(ctx, u.ID); err != nil {
				t.Errorf("borrar usuario %s: %v", u.ID, err)
			}
		}
	}
	os, err := idp.ListarOrganizaciones(ctx)
	if err != nil {
		t.Fatalf("limpieza: %v", err)
	}
	for _, o := range os {
		if borrar(o.Attributes, identidad.AttrLegacyEmpresa) {
			if err := idp.BorrarOrganizacion(ctx, o.ID); err != nil {
				t.Errorf("borrar organización %s: %v", o.ID, err)
			}
		}
	}
}

func decodificarB64(s string) ([]byte, error) { return base64.RawURLEncoding.DecodeString(s) }
