// Package kcadmin: cliente mínimo de la Admin API de Keycloak 26.8 para la
// carga de identidad (02-identidad T7). Autentica con la cuenta de servicio
// svc-migracion (client_credentials, libs-go/auth.TokenSource); sus permisos
// (FGAP v2 + view-users/view-organizations para los listados) están en
// identidad/realm y identidad/realm-fgap (R147).
//
// Cada llamada usa el ctx del llamador (deadline y cancelación, ADR-007) y el
// timeout del http.Client.
package kcadmin

import (
	"bytes"
	"context"
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha512"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
)

// ClienteAPI: dueño de los roles de empresa (design §2).
const ClienteAPI = "sisventas-api"

// Errores tipados.
var (
	ErrNoEncontrado = errors.New("kcadmin: no encontrado")
	ErrConflicto    = errors.New("kcadmin: conflicto (ya existe)")
)

// ErrHTTP: estado inesperado.
type ErrHTTP struct {
	Metodo, Ruta string
	Estado       int
	Cuerpo       string
}

func (e *ErrHTTP) Error() string {
	return fmt.Sprintf("kcadmin: %s %s → %d %s", e.Metodo, e.Ruta, e.Estado, e.Cuerpo)
}

// Rol (representación mínima que acepta role-mappings).
type Rol struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// Organizacion del IdP.
type Organizacion struct {
	ID         string              `json:"id,omitempty"`
	Alias      string              `json:"alias"`
	Name       string              `json:"name"`
	Enabled    bool                `json:"enabled"`
	Attributes map[string][]string `json:"attributes,omitempty"`
	Domains    []any               `json:"domains,omitempty"`
}

// Grupo de organización. Sin id al crearlo: con "id" KC busca un grupo
// existente (404).
type Grupo struct {
	ID   string `json:"id,omitempty"`
	Name string `json:"name"`
}

// Credencial al crear el usuario. Con Value, KC aplica la política de
// contraseñas del realm; con CredentialData + SecretData (hash ya calculado,
// ver CredencialHash) la importa tal cual, sin aplicarla.
type Credencial struct {
	Type           string `json:"type"`
	Value          string `json:"value,omitempty"`
	CredentialData string `json:"credentialData,omitempty"`
	SecretData     string `json:"secretData,omitempty"`
	Temporary      bool   `json:"temporary"`
}

// Parámetros del proveedor pbkdf2-sha512 de Keycloak (los de su fábrica por
// defecto). Al primer login KC vuelve a hashear con el algoritmo del realm.
const (
	AlgoritmoHash   = "pbkdf2-sha512"
	IteracionesHash = 210000
	largoHash       = 64 // 512 bits
	largoSal        = 16
)

type datosCredencial struct {
	HashIterations       int               `json:"hashIterations"`
	Algorithm            string            `json:"algorithm"`
	AdditionalParameters map[string]string `json:"additionalParameters"`
}

type secretoCredencial struct {
	Value                string            `json:"value"`
	Salt                 string            `json:"salt"`
	AdditionalParameters map[string]string `json:"additionalParameters"`
}

// CredencialHash arma una credencial de contraseña con el hash PBKDF2-SHA512
// ya calculado (sal aleatoria). Keycloak no le aplica la política del realm:
// solo para los usuarios de prueba de la carga local (R148).
func CredencialHash(clave string) (Credencial, error) {
	sal := make([]byte, largoSal)
	if _, err := rand.Read(sal); err != nil {
		return Credencial{}, err
	}
	h, err := pbkdf2.Key(sha512.New, clave, sal, IteracionesHash, largoHash)
	if err != nil {
		return Credencial{}, err
	}
	cd, err := json.Marshal(datosCredencial{IteracionesHash, AlgoritmoHash, map[string]string{}})
	if err != nil {
		return Credencial{}, err
	}
	sd, err := json.Marshal(secretoCredencial{base64.StdEncoding.EncodeToString(h), base64.StdEncoding.EncodeToString(sal), map[string]string{}})
	if err != nil {
		return Credencial{}, err
	}
	return Credencial{Type: "password", CredentialData: string(cd), SecretData: string(sd)}, nil
}

// ComprobarCredencial dice si c (de CredencialHash) corresponde a clave.
func ComprobarCredencial(c Credencial, clave string) bool {
	var cd datosCredencial
	var sd secretoCredencial
	if json.Unmarshal([]byte(c.CredentialData), &cd) != nil || json.Unmarshal([]byte(c.SecretData), &sd) != nil || cd.Algorithm != AlgoritmoHash {
		return false
	}
	sal, err1 := base64.StdEncoding.DecodeString(sd.Salt)
	want, err2 := base64.StdEncoding.DecodeString(sd.Value)
	if err1 != nil || err2 != nil {
		return false
	}
	h, err := pbkdf2.Key(sha512.New, clave, sal, cd.HashIterations, len(want))
	return err == nil && subtle.ConstantTimeCompare(h, want) == 1
}

// Usuario del IdP.
type Usuario struct {
	ID              string              `json:"id,omitempty"`
	Username        string              `json:"username,omitempty"`
	Email           string              `json:"email"`
	FirstName       string              `json:"firstName"`
	LastName        string              `json:"lastName"`
	Enabled         bool                `json:"enabled"`
	EmailVerified   bool                `json:"emailVerified"`
	Attributes      map[string][]string `json:"attributes,omitempty"`
	RequiredActions []string            `json:"requiredActions"`
	Credentials     []Credencial        `json:"credentials,omitempty"`
}

// Cliente de la Admin API del realm.
type Cliente struct {
	base string // http://keycloak:8080/admin/realms/sisventas
	http *http.Client

	api      string // UUID de sisventas-api (perezoso)
	rolesAPI map[string]Rol
}

// Nuevo: base = URL de la Admin API del realm; cli debe autenticar (p. ej.
// Transport de libs-go/auth con el TokenSource de svc-migracion).
func Nuevo(base string, cli *http.Client) *Cliente {
	return &Cliente{base: strings.TrimRight(base, "/"), http: cli}
}

// Hacer ejecuta una petición: cuerpo (si no es nil) va como JSON; la
// respuesta se decodifica en v (si no es nil). Devuelve la cabecera
// Location (creaciones). 404 → ErrNoEncontrado; 409 → ErrConflicto.
func (c *Cliente) Hacer(ctx context.Context, metodo, ruta string, cuerpo, v any) (string, error) {
	var r io.Reader
	if cuerpo != nil {
		b, err := json.Marshal(cuerpo)
		if err != nil {
			return "", err
		}
		r = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, metodo, c.base+ruta, r)
	if err != nil {
		return "", err
	}
	if cuerpo != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("Accept", "application/json")
	res, err := c.http.Do(req)
	if err != nil {
		return "", fmt.Errorf("kcadmin: %s %s: %w", metodo, ruta, err)
	}
	defer func() { _ = res.Body.Close() }()
	switch {
	case res.StatusCode == http.StatusNotFound:
		_, _ = io.Copy(io.Discard, res.Body)
		return "", fmt.Errorf("%w: %s %s", ErrNoEncontrado, metodo, ruta)
	case res.StatusCode == http.StatusConflict:
		_, _ = io.Copy(io.Discard, res.Body)
		return "", fmt.Errorf("%w: %s %s", ErrConflicto, metodo, ruta)
	case res.StatusCode < 200 || res.StatusCode > 299:
		b, _ := io.ReadAll(io.LimitReader(res.Body, 512))
		return "", &ErrHTTP{Metodo: metodo, Ruta: ruta, Estado: res.StatusCode, Cuerpo: strings.TrimSpace(string(b))}
	}
	if v != nil && res.StatusCode != http.StatusNoContent {
		if err := json.NewDecoder(res.Body).Decode(v); err != nil {
			return "", fmt.Errorf("kcadmin: %s %s: respuesta: %w", metodo, ruta, err)
		}
	}
	return res.Header.Get("Location"), nil
}

func idDeLocation(loc string) (string, error) {
	i := strings.LastIndex(loc, "/")
	if loc == "" || i < 0 || i == len(loc)-1 {
		return "", fmt.Errorf("kcadmin: sin Location en la creación (%q)", loc)
	}
	return loc[i+1:], nil
}

func attrIgual(attrs map[string][]string, clave, valor string) bool {
	v := attrs[clave]
	return len(v) == 1 && v[0] == valor
}

// --- Organizaciones ---

// BuscarOrganizacionPorAtributo: la organización con attributes[clave] = valor
// (q= filtra en el servidor; se verifica igualdad exacta).
func (c *Cliente) BuscarOrganizacionPorAtributo(ctx context.Context, clave, valor string) (*Organizacion, error) {
	var l []Organizacion
	q := url.Values{"q": {clave + ":" + valor}, "briefRepresentation": {"false"}, "max": {"100"}}
	if _, err := c.Hacer(ctx, http.MethodGet, "/organizations?"+q.Encode(), nil, &l); err != nil {
		return nil, err
	}
	var hallada *Organizacion
	for i := range l {
		if attrIgual(l[i].Attributes, clave, valor) {
			if hallada != nil {
				return nil, fmt.Errorf("kcadmin: más de una organización con %s=%s", clave, valor)
			}
			hallada = &l[i]
		}
	}
	return hallada, nil
}

// ListarOrganizaciones (todas, con atributos).
func (c *Cliente) ListarOrganizaciones(ctx context.Context) ([]Organizacion, error) {
	var l []Organizacion
	_, err := c.Hacer(ctx, http.MethodGet, "/organizations?briefRepresentation=false&max=1000", nil, &l)
	return l, err
}

// CrearOrganizacion devuelve su id.
func (c *Cliente) CrearOrganizacion(ctx context.Context, o Organizacion) (string, error) {
	loc, err := c.Hacer(ctx, http.MethodPost, "/organizations", o, nil)
	if err != nil {
		return "", err
	}
	return idDeLocation(loc)
}

// ActualizarOrganizacion (representación completa).
func (c *Cliente) ActualizarOrganizacion(ctx context.Context, o Organizacion) error {
	_, err := c.Hacer(ctx, http.MethodPut, "/organizations/"+url.PathEscape(o.ID), o, nil)
	return err
}

// BorrarOrganizacion (solo pruebas y limpieza local).
func (c *Cliente) BorrarOrganizacion(ctx context.Context, id string) error {
	_, err := c.Hacer(ctx, http.MethodDelete, "/organizations/"+url.PathEscape(id), nil, nil)
	return err
}

// MiembrosOrganizacion: ids de los miembros.
func (c *Cliente) MiembrosOrganizacion(ctx context.Context, org string) ([]string, error) {
	var l []Usuario
	if _, err := c.Hacer(ctx, http.MethodGet, "/organizations/"+url.PathEscape(org)+"/members?max=10000", nil, &l); err != nil {
		return nil, err
	}
	return ids(l), nil
}

// AgregarMiembro a la organización.
func (c *Cliente) AgregarMiembro(ctx context.Context, org, usuario string) error {
	_, err := c.Hacer(ctx, http.MethodPost, "/organizations/"+url.PathEscape(org)+"/members", usuario, nil)
	return err
}

// GruposOrganizacion: grupos de primer nivel de la organización.
func (c *Cliente) GruposOrganizacion(ctx context.Context, org string) ([]Grupo, error) {
	var l []Grupo
	_, err := c.Hacer(ctx, http.MethodGet, "/organizations/"+url.PathEscape(org)+"/groups?max=1000", nil, &l)
	return l, err
}

// CrearGrupoOrganizacion y devolverlo (KC no siempre devuelve Location: se
// vuelve a listar por nombre).
func (c *Cliente) CrearGrupoOrganizacion(ctx context.Context, org, nombre string) (Grupo, error) {
	if _, err := c.Hacer(ctx, http.MethodPost, "/organizations/"+url.PathEscape(org)+"/groups", Grupo{Name: nombre}, nil); err != nil {
		return Grupo{}, err
	}
	gs, err := c.GruposOrganizacion(ctx, org)
	if err != nil {
		return Grupo{}, err
	}
	for _, g := range gs {
		if g.Name == nombre {
			return g, nil
		}
	}
	return Grupo{}, fmt.Errorf("kcadmin: el grupo %s no aparece tras crearlo", nombre)
}

func rutaGrupo(org, grupo string) string {
	return "/organizations/" + url.PathEscape(org) + "/groups/" + url.PathEscape(grupo)
}

// RolesAPIGrupo: roles de sisventas-api asignados al grupo.
func (c *Cliente) RolesAPIGrupo(ctx context.Context, org, grupo string) ([]string, error) {
	api, err := c.idAPI(ctx)
	if err != nil {
		return nil, err
	}
	var l []Rol
	if _, err := c.Hacer(ctx, http.MethodGet, rutaGrupo(org, grupo)+"/role-mappings/clients/"+api, nil, &l); err != nil {
		return nil, err
	}
	out := make([]string, len(l))
	for i, r := range l {
		out[i] = r.Name
	}
	return out, nil
}

// AsignarRolAPIGrupo: rol de sisventas-api al grupo (idempotente en KC).
func (c *Cliente) AsignarRolAPIGrupo(ctx context.Context, org, grupo, rol string) error {
	r, err := c.rolAPI(ctx, rol)
	if err != nil {
		return err
	}
	_, err = c.Hacer(ctx, http.MethodPost, rutaGrupo(org, grupo)+"/role-mappings/clients/"+c.api, []Rol{r}, nil)
	return err
}

// MiembrosGrupo: ids.
func (c *Cliente) MiembrosGrupo(ctx context.Context, org, grupo string) ([]string, error) {
	var l []Usuario
	if _, err := c.Hacer(ctx, http.MethodGet, rutaGrupo(org, grupo)+"/members?max=10000", nil, &l); err != nil {
		return nil, err
	}
	return ids(l), nil
}

// AgregarAGrupo / QuitarDeGrupo (miembros de un grupo de organización).
func (c *Cliente) AgregarAGrupo(ctx context.Context, org, grupo, usuario string) error {
	_, err := c.Hacer(ctx, http.MethodPut, rutaGrupo(org, grupo)+"/members/"+url.PathEscape(usuario), nil, nil)
	return err
}

// QuitarDeGrupo saca al usuario del grupo.
func (c *Cliente) QuitarDeGrupo(ctx context.Context, org, grupo, usuario string) error {
	_, err := c.Hacer(ctx, http.MethodDelete, rutaGrupo(org, grupo)+"/members/"+url.PathEscape(usuario), nil, nil)
	return err
}

// --- Usuarios ---

// BuscarUsuarioPorAtributo: el usuario con attributes[clave] = valor.
func (c *Cliente) BuscarUsuarioPorAtributo(ctx context.Context, clave, valor string) (*Usuario, error) {
	var l []Usuario
	q := url.Values{"q": {clave + ":" + valor}, "briefRepresentation": {"false"}, "max": {"100"}}
	if _, err := c.Hacer(ctx, http.MethodGet, "/users?"+q.Encode(), nil, &l); err != nil {
		return nil, err
	}
	var hallado *Usuario
	for i := range l {
		if attrIgual(l[i].Attributes, clave, valor) {
			if hallado != nil {
				return nil, fmt.Errorf("kcadmin: más de un usuario con %s=%s", clave, valor)
			}
			hallado = &l[i]
		}
	}
	return hallado, nil
}

// BuscarUsuarioPorEmail (exacto; el email es único en el realm).
func (c *Cliente) BuscarUsuarioPorEmail(ctx context.Context, email string) (*Usuario, error) {
	var l []Usuario
	q := url.Values{"email": {email}, "exact": {"true"}, "briefRepresentation": {"false"}}
	if _, err := c.Hacer(ctx, http.MethodGet, "/users?"+q.Encode(), nil, &l); err != nil {
		return nil, err
	}
	for i := range l {
		if strings.EqualFold(l[i].Email, email) {
			return &l[i], nil
		}
	}
	return nil, nil
}

// ListarUsuarios (todos, con atributos; solo pruebas y limpieza local).
func (c *Cliente) ListarUsuarios(ctx context.Context) ([]Usuario, error) {
	var l []Usuario
	_, err := c.Hacer(ctx, http.MethodGet, "/users?briefRepresentation=false&max=10000", nil, &l)
	return l, err
}

// CrearUsuario devuelve su id (sub).
func (c *Cliente) CrearUsuario(ctx context.Context, u Usuario) (string, error) {
	loc, err := c.Hacer(ctx, http.MethodPost, "/users", u, nil)
	if err != nil {
		return "", err
	}
	return idDeLocation(loc)
}

// ActualizarUsuario (perfil y atributos; sin credenciales).
func (c *Cliente) ActualizarUsuario(ctx context.Context, u Usuario) error {
	u.Credentials = nil
	_, err := c.Hacer(ctx, http.MethodPut, "/users/"+url.PathEscape(u.ID), u, nil)
	return err
}

// BorrarUsuario (solo pruebas y limpieza local).
func (c *Cliente) BorrarUsuario(ctx context.Context, id string) error {
	_, err := c.Hacer(ctx, http.MethodDelete, "/users/"+url.PathEscape(id), nil, nil)
	return err
}

// OrganizacionesDeUsuario: ids de las organizaciones de las que es miembro.
func (c *Cliente) OrganizacionesDeUsuario(ctx context.Context, usuario string) ([]string, error) {
	var l []Organizacion
	if _, err := c.Hacer(ctx, http.MethodGet, "/organizations/members/"+url.PathEscape(usuario)+"/organizations?briefRepresentation=true", nil, &l); err != nil {
		return nil, err
	}
	out := make([]string, len(l))
	for i, o := range l {
		out[i] = o.ID
	}
	return out, nil
}

// RolesRealm: roles de realm asignados directamente.
func (c *Cliente) RolesRealm(ctx context.Context, usuario string) ([]string, error) {
	var l []Rol
	if _, err := c.Hacer(ctx, http.MethodGet, "/users/"+url.PathEscape(usuario)+"/role-mappings/realm", nil, &l); err != nil {
		return nil, err
	}
	out := make([]string, len(l))
	for i, r := range l {
		out[i] = r.Name
	}
	return out, nil
}

// rolRealm: representación del rol de realm. svc-migracion no puede leer los
// roles del realm (view-realm): los busca entre los que puede asignar al
// usuario (/available, filtrado por FGAP: solo platform-admin, R147).
func (c *Cliente) rolRealm(ctx context.Context, usuario, nombre string, asignados bool) (Rol, error) {
	ruta := "/users/" + url.PathEscape(usuario) + "/role-mappings/realm"
	if !asignados {
		ruta += "/available"
	}
	var l []Rol
	if _, err := c.Hacer(ctx, http.MethodGet, ruta, nil, &l); err != nil {
		return Rol{}, err
	}
	for _, r := range l {
		if r.Name == nombre {
			return r, nil
		}
	}
	return Rol{}, fmt.Errorf("%w: rol de realm %s", ErrNoEncontrado, nombre)
}

// AsignarRolRealm al usuario.
func (c *Cliente) AsignarRolRealm(ctx context.Context, usuario, nombre string) error {
	r, err := c.rolRealm(ctx, usuario, nombre, false)
	if err != nil {
		return err
	}
	_, err = c.Hacer(ctx, http.MethodPost, "/users/"+url.PathEscape(usuario)+"/role-mappings/realm", []Rol{r}, nil)
	return err
}

// QuitarRolRealm al usuario.
func (c *Cliente) QuitarRolRealm(ctx context.Context, usuario, nombre string) error {
	r, err := c.rolRealm(ctx, usuario, nombre, true)
	if err != nil {
		return err
	}
	_, err = c.Hacer(ctx, http.MethodDelete, "/users/"+url.PathEscape(usuario)+"/role-mappings/realm", []Rol{r}, nil)
	return err
}

// --- sisventas-api ---

func (c *Cliente) idAPI(ctx context.Context) (string, error) {
	if c.api != "" {
		return c.api, nil
	}
	var l []struct {
		ID       string `json:"id"`
		ClientID string `json:"clientId"`
	}
	if _, err := c.Hacer(ctx, http.MethodGet, "/clients?"+url.Values{"clientId": {ClienteAPI}}.Encode(), nil, &l); err != nil {
		return "", err
	}
	for _, x := range l {
		if x.ClientID == ClienteAPI {
			c.api = x.ID
			return c.api, nil
		}
	}
	return "", fmt.Errorf("%w: cliente %s", ErrNoEncontrado, ClienteAPI)
}

func (c *Cliente) rolAPI(ctx context.Context, nombre string) (Rol, error) {
	api, err := c.idAPI(ctx)
	if err != nil {
		return Rol{}, err
	}
	if c.rolesAPI == nil {
		var l []Rol
		if _, err := c.Hacer(ctx, http.MethodGet, "/clients/"+api+"/roles", nil, &l); err != nil {
			return Rol{}, err
		}
		c.rolesAPI = map[string]Rol{}
		for _, r := range l {
			c.rolesAPI[r.Name] = r
		}
	}
	r, ok := c.rolesAPI[nombre]
	if !ok {
		return Rol{}, fmt.Errorf("%w: rol %s de %s", ErrNoEncontrado, nombre, ClienteAPI)
	}
	return r, nil
}

func ids(l []Usuario) []string {
	out := make([]string, len(l))
	for i, u := range l {
		out[i] = u.ID
	}
	return out
}
