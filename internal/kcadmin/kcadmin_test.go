package kcadmin

import (
	"context"
	"crypto/pbkdf2"
	"crypto/sha512"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

// servidor: Admin API falsa con respuestas por "MÉTODO ruta?query".
type servidor struct {
	mu       sync.Mutex
	resp     map[string]func(w http.ResponseWriter, cuerpo string)
	llamadas []string
	cuerpos  map[string]string
}

func nuevoServidor(t *testing.T) (*servidor, *Cliente) {
	s := &servidor{resp: map[string]func(http.ResponseWriter, string){}, cuerpos: map[string]string{}}
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		clave := r.Method + " " + strings.TrimPrefix(r.URL.Path, "/admin/realms/sisventas")
		if r.URL.RawQuery != "" {
			clave += "?" + r.URL.RawQuery
		}
		s.mu.Lock()
		s.llamadas = append(s.llamadas, clave)
		s.cuerpos[clave] = string(b)
		f, ok := s.resp[clave]
		s.mu.Unlock()
		if !ok {
			t.Logf("sin respuesta para %s", clave)
			w.WriteHeader(http.StatusTeapot)
			return
		}
		f(w, string(b))
	}))
	t.Cleanup(ts.Close)
	return s, Nuevo(ts.URL+"/admin/realms/sisventas/", ts.Client())
}

func jsonResp(v any) func(http.ResponseWriter, string) {
	return func(w http.ResponseWriter, _ string) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(v)
	}
}

func estado(code int, loc string) func(http.ResponseWriter, string) {
	return func(w http.ResponseWriter, _ string) {
		if loc != "" {
			w.Header().Set("Location", loc)
		}
		w.WriteHeader(code)
	}
}

func TestHacer_Errores(t *testing.T) {
	s, c := nuevoServidor(t)
	ctx := context.Background()
	s.resp["GET /x"] = estado(404, "")
	s.resp["GET /y"] = estado(409, "")
	s.resp["GET /z"] = func(w http.ResponseWriter, _ string) { w.WriteHeader(403); _, _ = w.Write([]byte(`{"error":"no"}`)) }
	if _, err := c.Hacer(ctx, "GET", "/x", nil, nil); !errors.Is(err, ErrNoEncontrado) {
		t.Errorf("404 → %v", err)
	}
	if _, err := c.Hacer(ctx, "GET", "/y", nil, nil); !errors.Is(err, ErrConflicto) {
		t.Errorf("409 → %v", err)
	}
	var eh *ErrHTTP
	if _, err := c.Hacer(ctx, "GET", "/z", nil, nil); !errors.As(err, &eh) || eh.Estado != 403 || !strings.Contains(eh.Error(), "no") {
		t.Errorf("403 → %v", err)
	}
	cctx, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := c.Hacer(cctx, "GET", "/x", nil, nil); !errors.Is(err, context.Canceled) {
		t.Errorf("cancelado → %v", err)
	}
}

func TestCrear_Location(t *testing.T) {
	s, c := nuevoServidor(t)
	ctx := context.Background()
	s.resp["POST /users"] = estado(201, "http://kc/admin/realms/sisventas/users/abc-123")
	s.resp["POST /organizations"] = estado(201, "")
	id, err := c.CrearUsuario(ctx, Usuario{Email: "a@x.test", Credentials: []Credencial{{Type: "password", Value: "x", Temporary: false}}})
	if err != nil || id != "abc-123" {
		t.Fatalf("id=%q err=%v", id, err)
	}
	if !strings.Contains(s.cuerpos["POST /users"], `"temporary":false`) || !strings.Contains(s.cuerpos["POST /users"], `"requiredActions":null`) {
		t.Errorf("cuerpo = %s", s.cuerpos["POST /users"])
	}
	if _, err := c.CrearOrganizacion(ctx, Organizacion{Alias: "t", Name: "n"}); err == nil {
		t.Error("sin Location debe fallar")
	}
}

func TestActualizarUsuario_SinCredenciales(t *testing.T) {
	s, c := nuevoServidor(t)
	s.resp["PUT /users/u1"] = estado(204, "")
	if err := c.ActualizarUsuario(context.Background(), Usuario{ID: "u1", Credentials: []Credencial{{Value: "secreto"}}}); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(s.cuerpos["PUT /users/u1"], "secreto") {
		t.Error("la actualización envió la contraseña")
	}
}

func TestBuscarPorAtributo_Exacto(t *testing.T) {
	s, c := nuevoServidor(t)
	ctx := context.Background()
	s.resp["GET /users?briefRepresentation=false&max=100&q=legacy_user_id%3A1"] = jsonResp([]Usuario{
		{ID: "u10", Attributes: map[string][]string{"legacy_user_id": {"10"}}},
		{ID: "u1", Attributes: map[string][]string{"legacy_user_id": {"1"}}},
	})
	u, err := c.BuscarUsuarioPorAtributo(ctx, "legacy_user_id", "1")
	if err != nil || u == nil || u.ID != "u1" {
		t.Fatalf("u=%+v err=%v", u, err)
	}
	s.resp["GET /organizations?briefRepresentation=false&max=100&q=legacy_empresa_id%3A2"] = jsonResp([]Organizacion{
		{ID: "o1", Attributes: map[string][]string{"legacy_empresa_id": {"2"}}},
		{ID: "o2", Attributes: map[string][]string{"legacy_empresa_id": {"2"}}},
	})
	if _, err := c.BuscarOrganizacionPorAtributo(ctx, "legacy_empresa_id", "2"); err == nil {
		t.Error("dos organizaciones con el mismo legacy_empresa_id deben fallar")
	}
	s.resp["GET /organizations?briefRepresentation=false&max=100&q=legacy_empresa_id%3A3"] = jsonResp([]Organizacion{})
	if o, err := c.BuscarOrganizacionPorAtributo(ctx, "legacy_empresa_id", "3"); o != nil || err != nil {
		t.Errorf("o=%v err=%v", o, err)
	}
	s.resp["GET /users?briefRepresentation=false&email=A%40x.test&exact=true"] = jsonResp([]Usuario{{ID: "u2", Email: "a@x.test"}})
	if u, err := c.BuscarUsuarioPorEmail(ctx, "A@x.test"); err != nil || u == nil || u.ID != "u2" {
		t.Errorf("email: u=%+v err=%v", u, err)
	}
}

func TestRolesAPI_YGrupos(t *testing.T) {
	s, c := nuevoServidor(t)
	ctx := context.Background()
	s.resp["GET /clients?clientId=sisventas-api"] = jsonResp([]map[string]string{{"id": "api-1", "clientId": "sisventas-api"}})
	s.resp["GET /clients/api-1/roles"] = jsonResp([]Rol{{ID: "r-v", Name: "vendedor"}, {ID: "r-c", Name: "cajero"}})
	s.resp["POST /organizations/o1/groups/g1/role-mappings/clients/api-1"] = estado(204, "")
	s.resp["GET /organizations/o1/groups/g1/role-mappings/clients/api-1"] = jsonResp([]Rol{{ID: "r-v", Name: "vendedor"}})
	s.resp["POST /organizations/o1/groups"] = estado(201, "")
	s.resp["GET /organizations/o1/groups?max=1000"] = jsonResp([]Grupo{{ID: "g1", Name: "rol-vendedor"}})

	if err := c.AsignarRolAPIGrupo(ctx, "o1", "g1", "vendedor"); err != nil {
		t.Fatal(err)
	}
	if got := s.cuerpos["POST /organizations/o1/groups/g1/role-mappings/clients/api-1"]; got != `[{"id":"r-v","name":"vendedor"}]` {
		t.Errorf("cuerpo = %s", got)
	}
	if err := c.AsignarRolAPIGrupo(ctx, "o1", "g1", "inexistente"); !errors.Is(err, ErrNoEncontrado) {
		t.Errorf("rol inexistente → %v", err)
	}
	rs, err := c.RolesAPIGrupo(ctx, "o1", "g1")
	if err != nil || len(rs) != 1 || rs[0] != "vendedor" {
		t.Errorf("roles = %v %v", rs, err)
	}
	g, err := c.CrearGrupoOrganizacion(ctx, "o1", "rol-vendedor")
	if err != nil || g.ID != "g1" {
		t.Errorf("grupo = %+v %v", g, err)
	}
	if got := s.cuerpos["POST /organizations/o1/groups"]; got != `{"name":"rol-cajero"}` && got != `{"name":"rol-vendedor"}` {
		t.Errorf("cuerpo del grupo = %s (sin id)", got)
	}
	if _, err := c.CrearGrupoOrganizacion(ctx, "o1", "rol-cajero"); err == nil {
		t.Error("grupo que no aparece tras crearlo debe fallar")
	}
	n := 0
	for _, l := range s.llamadas {
		if l == "GET /clients?clientId=sisventas-api" {
			n++
		}
	}
	if n != 1 {
		t.Errorf("el UUID de sisventas-api se pidió %d veces (caché)", n)
	}
}

func TestRolRealm_PorDisponibles(t *testing.T) {
	s, c := nuevoServidor(t)
	ctx := context.Background()
	s.resp["GET /users/u1/role-mappings/realm/available"] = jsonResp([]Rol{{ID: "p1", Name: "platform-admin"}})
	s.resp["POST /users/u1/role-mappings/realm"] = estado(204, "")
	s.resp["GET /users/u1/role-mappings/realm"] = jsonResp([]Rol{{ID: "p1", Name: "platform-admin"}, {ID: "d", Name: "default-roles-sisventas"}})
	s.resp["DELETE /users/u1/role-mappings/realm"] = estado(204, "")
	if err := c.AsignarRolRealm(ctx, "u1", "platform-admin"); err != nil {
		t.Fatal(err)
	}
	if s.cuerpos["POST /users/u1/role-mappings/realm"] != `[{"id":"p1","name":"platform-admin"}]` {
		t.Errorf("cuerpo = %s", s.cuerpos["POST /users/u1/role-mappings/realm"])
	}
	if err := c.AsignarRolRealm(ctx, "u1", "otro"); !errors.Is(err, ErrNoEncontrado) {
		t.Errorf("rol no disponible → %v", err)
	}
	rs, err := c.RolesRealm(ctx, "u1")
	if err != nil || len(rs) != 2 {
		t.Errorf("roles = %v %v", rs, err)
	}
	if err := c.QuitarRolRealm(ctx, "u1", "platform-admin"); err != nil {
		t.Error(err)
	}
}

func TestMiembros(t *testing.T) {
	s, c := nuevoServidor(t)
	ctx := context.Background()
	s.resp["GET /organizations/o1/members?max=10000"] = jsonResp([]Usuario{{ID: "u1"}, {ID: "u2"}})
	s.resp["POST /organizations/o1/members"] = estado(201, "")
	s.resp["GET /organizations/o1/groups/g1/members?max=10000"] = jsonResp([]Usuario{{ID: "u1"}})
	s.resp["PUT /organizations/o1/groups/g1/members/u2"] = estado(204, "")
	s.resp["DELETE /organizations/o1/groups/g1/members/u1"] = estado(204, "")
	s.resp["GET /organizations/members/u1/organizations?briefRepresentation=true"] = jsonResp([]Organizacion{{ID: "o1"}})
	s.resp["PUT /organizations/o1"] = estado(204, "")
	s.resp["DELETE /organizations/o1"] = estado(204, "")
	s.resp["DELETE /users/u1"] = estado(204, "")
	s.resp["GET /users?briefRepresentation=false&max=10000"] = jsonResp([]Usuario{{ID: "u1"}})
	s.resp["GET /organizations?briefRepresentation=false&max=1000"] = jsonResp([]Organizacion{{ID: "o1"}})

	if ms, err := c.MiembrosOrganizacion(ctx, "o1"); err != nil || len(ms) != 2 {
		t.Errorf("miembros = %v %v", ms, err)
	}
	if err := c.AgregarMiembro(ctx, "o1", "u3"); err != nil || s.cuerpos["POST /organizations/o1/members"] != `"u3"` {
		t.Errorf("agregar miembro: %v cuerpo=%s", err, s.cuerpos["POST /organizations/o1/members"])
	}
	if ms, err := c.MiembrosGrupo(ctx, "o1", "g1"); err != nil || len(ms) != 1 {
		t.Errorf("miembros grupo = %v %v", ms, err)
	}
	for _, err := range []error{
		c.AgregarAGrupo(ctx, "o1", "g1", "u2"), c.QuitarDeGrupo(ctx, "o1", "g1", "u1"),
		c.ActualizarOrganizacion(ctx, Organizacion{ID: "o1"}), c.BorrarOrganizacion(ctx, "o1"), c.BorrarUsuario(ctx, "u1"),
	} {
		if err != nil {
			t.Error(err)
		}
	}
	if os, err := c.OrganizacionesDeUsuario(ctx, "u1"); err != nil || len(os) != 1 {
		t.Errorf("orgs de usuario = %v %v", os, err)
	}
	if us, err := c.ListarUsuarios(ctx); err != nil || len(us) != 1 {
		t.Errorf("usuarios = %v %v", us, err)
	}
	if os, err := c.ListarOrganizaciones(ctx); err != nil || len(os) != 1 {
		t.Errorf("organizaciones = %v %v", os, err)
	}
}

func TestCredencialHash(t *testing.T) {
	c, err := CredencialHash("123")
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(c)
	if strings.Contains(string(b), `"value":"123"`) || strings.Contains(string(b), `"value":`+`"`+`123`) {
		t.Fatalf("la clave va en claro: %s", b)
	}
	var cd struct {
		HashIterations int    `json:"hashIterations"`
		Algorithm      string `json:"algorithm"`
	}
	var sd struct{ Value, Salt string }
	if err := json.Unmarshal([]byte(c.CredentialData), &cd); err != nil || cd.Algorithm != "pbkdf2-sha512" || cd.HashIterations != 210000 {
		t.Fatalf("credentialData = %s (%v)", c.CredentialData, err)
	}
	if err := json.Unmarshal([]byte(c.SecretData), &sd); err != nil {
		t.Fatal(err)
	}
	sal, _ := base64.StdEncoding.DecodeString(sd.Salt)
	h, _ := pbkdf2.Key(sha512.New, "123", sal, 210000, 64)
	if len(sal) != 16 || sd.Value != base64.StdEncoding.EncodeToString(h) || c.Type != "password" || c.Temporary {
		t.Fatalf("secretData no corresponde: %+v", c)
	}
	if !ComprobarCredencial(c, "123") || ComprobarCredencial(c, "1234") {
		t.Fatal("ComprobarCredencial")
	}
	if c2, _ := CredencialHash("123"); c2.SecretData == c.SecretData {
		t.Fatal("la sal no es aleatoria")
	}
}
