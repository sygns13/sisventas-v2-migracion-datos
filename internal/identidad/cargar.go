package identidad

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/google/uuid"

	"github.com/sygns13/sisventas-v2-migracion-datos/internal/kcadmin"
)

// Atributos que la carga escribe en el IdP (declarados en el perfil de usuario
// del realm: los no declarados se descartan sin aviso).
const (
	AttrLegacyUser    = "legacy_user_id"
	AttrUsernameLeg   = "username_legado"
	AttrMFA           = "mfa_requerido"
	AttrLegacyEmpresa = "legacy_empresa_id"
	AttrRUC           = "ruc"
	AttrMFAEmpresa    = "mfa_obligatorio_admins"
	PrefijoGrupoRol   = "rol-"
)

// IdP: operaciones de la Admin API que usa la carga (kcadmin.Cliente).
type IdP interface {
	BuscarOrganizacionPorAtributo(ctx context.Context, clave, valor string) (*kcadmin.Organizacion, error)
	CrearOrganizacion(ctx context.Context, o kcadmin.Organizacion) (string, error)
	ActualizarOrganizacion(ctx context.Context, o kcadmin.Organizacion) error
	MiembrosOrganizacion(ctx context.Context, org string) ([]string, error)
	AgregarMiembro(ctx context.Context, org, usuario string) error
	GruposOrganizacion(ctx context.Context, org string) ([]kcadmin.Grupo, error)
	CrearGrupoOrganizacion(ctx context.Context, org, nombre string) (kcadmin.Grupo, error)
	RolesAPIGrupo(ctx context.Context, org, grupo string) ([]string, error)
	AsignarRolAPIGrupo(ctx context.Context, org, grupo, rol string) error
	MiembrosGrupo(ctx context.Context, org, grupo string) ([]string, error)
	AgregarAGrupo(ctx context.Context, org, grupo, usuario string) error
	QuitarDeGrupo(ctx context.Context, org, grupo, usuario string) error
	BuscarUsuarioPorAtributo(ctx context.Context, clave, valor string) (*kcadmin.Usuario, error)
	BuscarUsuarioPorEmail(ctx context.Context, email string) (*kcadmin.Usuario, error)
	CrearUsuario(ctx context.Context, u kcadmin.Usuario) (string, error)
	ActualizarUsuario(ctx context.Context, u kcadmin.Usuario) error
	RolesRealm(ctx context.Context, usuario string) ([]string, error)
	AsignarRolRealm(ctx context.Context, usuario, rol string) error
	QuitarRolRealm(ctx context.Context, usuario, rol string) error
}

// Opciones de la carga.
type Opciones struct {
	// ClavePrueba: contraseña fija de los usuarios de prueba (R148), solo al
	// crearlos; sin "cambiar contraseña". Nunca se imprime.
	ClavePrueba string
	// NuevoTenantID genera el tenant_id de una organización nueva (UUIDv7,
	// ADR-012; R149). nil = uuid.NewV7.
	NuevoTenantID func() (uuid.UUID, error)
}

// MapaEmpresa: legacy empresa → tenant_id (alias de la organización).
type MapaEmpresa struct {
	LegacyEmpresaID int64  `json:"legacy_empresa_id"`
	TenantID        string `json:"tenant_id"`
	OrganizacionID  string `json:"organizacion_id"`
}

// MapaUsuario: legacy_user_id → sub (H-IDN-08). Usuarios fusionados por email
// comparten el sub.
type MapaUsuario struct {
	LegacyUserID int64  `json:"legacy_user_id"`
	Sub          string `json:"sub"`
}

// Mapa legacy → v2 (archivo local ignorado por git hasta la BD de 03).
type Mapa struct {
	Empresas []MapaEmpresa `json:"empresas"`
	Usuarios []MapaUsuario `json:"usuarios"`
}

// Fallo de un elemento (la carga sigue con el resto).
type Fallo struct {
	Que    string `json:"que"`
	Motivo string `json:"motivo"`
}

// Resultado de la carga.
type Resultado struct {
	OrganizacionesCreadas      int     `json:"organizaciones_creadas"`
	OrganizacionesActualizadas int     `json:"organizaciones_actualizadas"`
	GruposCreados              int     `json:"grupos_creados"`
	RolesDeGrupoAsignados      int     `json:"roles_de_grupo_asignados"`
	UsuariosCreados            int     `json:"usuarios_creados"`
	UsuariosActualizados       int     `json:"usuarios_actualizados"`
	MembresiasAgregadas        int     `json:"membresias_agregadas"`
	GruposAgregados            int     `json:"grupos_agregados"`
	GruposQuitados             int     `json:"grupos_quitados"`
	PlatformAdminAsignados     int     `json:"platform_admin_asignados"`
	PlatformAdminQuitados      int     `json:"platform_admin_quitados"`
	Fallos                     []Fallo `json:"fallos"`
	Mapa                       Mapa    `json:"-"`
}

// Cambios: escrituras hechas en el IdP (0 en una reejecución sin cambios).
func (r Resultado) Cambios() int {
	return r.OrganizacionesCreadas + r.OrganizacionesActualizadas + r.GruposCreados + r.RolesDeGrupoAsignados +
		r.UsuariosCreados + r.UsuariosActualizados + r.MembresiasAgregadas + r.GruposAgregados + r.GruposQuitados +
		r.PlatformAdminAsignados + r.PlatformAdminQuitados
}

// ErrConflictoEmail: el email ya es de un usuario del IdP que no vino de la
// migración (sin legacy_user_id o con otro): no se toca.
var ErrConflictoEmail = errors.New("el email ya existe en el IdP con otro origen")

// Cargar aplica el plan en el IdP. Idempotente: organizaciones por
// legacy_empresa_id, usuarios por legacy_user_id; solo escribe lo que difiere.
// Un error de un elemento se registra en Fallos y la carga sigue; los errores
// de contexto (deadline, cancelación) la cortan.
func Cargar(ctx context.Context, idp IdP, p Plan, op Opciones) (Resultado, error) {
	res := Resultado{Fallos: []Fallo{}, Mapa: Mapa{Empresas: []MapaEmpresa{}, Usuarios: []MapaUsuario{}}}
	if op.ClavePrueba == "" {
		return res, errors.New("falta la clave de prueba")
	}
	// Hash ya calculado, uno por corrida (todos llevan la misma clave): KC no
	// le aplica la política del realm (length(10)), así la clave de prueba
	// puede ser corta (R148, solo local).
	cred, err := kcadmin.CredencialHash(op.ClavePrueba)
	if err != nil {
		return res, fmt.Errorf("hash de la clave de prueba: %w", err)
	}
	if op.NuevoTenantID == nil {
		op.NuevoTenantID = uuid.NewV7
	}
	fallo := func(que string, err error) error {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		res.Fallos = append(res.Fallos, Fallo{Que: que, Motivo: err.Error()})
		return nil
	}

	orgs := map[int64]string{} // legacy empresa → id de organización
	for _, e := range p.Empresas {
		id, err := cargarEmpresa(ctx, idp, e, op, &res)
		if err != nil {
			if err := fallo(fmt.Sprintf("empresa %d", e.LegacyID), err); err != nil {
				return res, err
			}
			continue
		}
		orgs[e.LegacyID] = id
	}

	for _, u := range p.Usuarios {
		if err := cargarUsuario(ctx, idp, u, orgs, cred, &res); err != nil {
			if err := fallo(fmt.Sprintf("usuario %d", u.LegacyUserID), err); err != nil {
				return res, err
			}
		}
	}
	return res, nil
}

func cargarEmpresa(ctx context.Context, idp IdP, e EmpresaPlan, op Opciones, res *Resultado) (string, error) {
	if op.NuevoTenantID == nil {
		op.NuevoTenantID = uuid.NewV7
	}
	m, err := AsegurarOrganizacion(ctx, idp, e, op.NuevoTenantID, res)
	if err != nil {
		return "", err
	}
	res.Mapa.Empresas = append(res.Mapa.Empresas, m)
	return m.OrganizacionID, nil
}

// OrganizacionIdP: lo que AsegurarOrganizacion necesita del IdP (también lo
// usa el módulo organizacion, 03 T10, que comparte la carga, design §8).
type OrganizacionIdP interface {
	BuscarOrganizacionPorAtributo(ctx context.Context, clave, valor string) (*kcadmin.Organizacion, error)
	CrearOrganizacion(ctx context.Context, o kcadmin.Organizacion) (string, error)
	ActualizarOrganizacion(ctx context.Context, o kcadmin.Organizacion) error
}

// AsegurarOrganizacion: la organización de la empresa legado (por
// legacy_empresa_id, R149), creada con alias = tenant_id nuevo (UUIDv7) si
// falta, o actualizada si difiere (nombre, enabled, atributos). Cuenta lo
// que escribe en res (organizaciones creadas/actualizadas).
func AsegurarOrganizacion(ctx context.Context, idp OrganizacionIdP, e EmpresaPlan, nuevoTenant func() (uuid.UUID, error), res *Resultado) (MapaEmpresa, error) {
	legacy := strconv.FormatInt(e.LegacyID, 10)
	o, err := idp.BuscarOrganizacionPorAtributo(ctx, AttrLegacyEmpresa, legacy)
	if err != nil {
		return MapaEmpresa{}, err
	}
	deseados := map[string][]string{AttrLegacyEmpresa: {legacy}, AttrRUC: {e.RUC}, AttrMFAEmpresa: {"false"}}
	var tenant string
	if o == nil {
		t, err := nuevoTenant()
		if err != nil {
			return MapaEmpresa{}, err
		}
		tenant = t.String()
		id, err := idp.CrearOrganizacion(ctx, kcadmin.Organizacion{Alias: tenant, Name: e.Nombre, Enabled: true, Attributes: deseados})
		if err != nil {
			return MapaEmpresa{}, fmt.Errorf("crear organización %q: %w", e.Nombre, err)
		}
		res.OrganizacionesCreadas++
		o = &kcadmin.Organizacion{ID: id, Alias: tenant}
	} else {
		tenant = o.Alias
		attrs := maps.Clone(o.Attributes)
		if attrs == nil {
			attrs = map[string][]string{}
		}
		cambia := o.Name != e.Nombre || !o.Enabled
		for k, v := range deseados {
			if !slices.Equal(attrs[k], v) {
				attrs[k], cambia = v, true
			}
		}
		if cambia {
			o.Name, o.Enabled, o.Attributes = e.Nombre, true, attrs
			if err := idp.ActualizarOrganizacion(ctx, *o); err != nil {
				return MapaEmpresa{}, fmt.Errorf("actualizar organización %q: %w", e.Nombre, err)
			}
			res.OrganizacionesActualizadas++
		}
	}
	return MapaEmpresa{LegacyEmpresaID: e.LegacyID, TenantID: tenant, OrganizacionID: o.ID}, nil
}

func cargarUsuario(ctx context.Context, idp IdP, u UsuarioPlan, orgs map[int64]string, cred kcadmin.Credencial, res *Resultado) error {
	for _, m := range u.Membresias {
		if _, ok := orgs[m.LegacyEmpresaID]; !ok {
			return fmt.Errorf("la organización de la empresa %d no se cargó", m.LegacyEmpresaID)
		}
	}
	legacy := strconv.FormatInt(u.LegacyUserID, 10)
	actual, err := idp.BuscarUsuarioPorAtributo(ctx, AttrLegacyUser, legacy)
	if err != nil {
		return err
	}
	if actual == nil {
		otro, err := idp.BuscarUsuarioPorEmail(ctx, u.Email)
		if err != nil {
			return err
		}
		if otro != nil {
			return fmt.Errorf("%w: %s", ErrConflictoEmail, u.Email)
		}
	}

	deseado := kcadmin.Usuario{
		Username:        u.Email,
		Email:           u.Email,
		FirstName:       u.Nombre,
		LastName:        u.Apellido,
		Enabled:         u.Habilitado,
		EmailVerified:   true, // datos de prueba: sin VERIFY_EMAIL (R148)
		RequiredActions: []string{},
	}
	attrs := map[string][]string{AttrLegacyUser: {legacy}, AttrUsernameLeg: {u.UsernameLegado}, AttrMFA: {"false"}}

	var sub string
	if actual == nil {
		deseado.Attributes = attrs
		deseado.Credentials = []kcadmin.Credencial{cred}
		sub, err = idp.CrearUsuario(ctx, deseado)
		if err != nil {
			return fmt.Errorf("crear usuario: %w", err)
		}
		res.UsuariosCreados++
	} else {
		sub = actual.ID
		merged := maps.Clone(actual.Attributes)
		if merged == nil {
			merged = map[string][]string{}
		}
		cambia := actual.Email != deseado.Email || actual.FirstName != deseado.FirstName ||
			actual.LastName != deseado.LastName || actual.Enabled != deseado.Enabled || !actual.EmailVerified
		for k, v := range attrs {
			if !slices.Equal(merged[k], v) {
				merged[k], cambia = v, true
			}
		}
		if cambia {
			deseado.ID, deseado.Username, deseado.Attributes = sub, actual.Username, merged
			deseado.RequiredActions = actual.RequiredActions
			if deseado.RequiredActions == nil {
				deseado.RequiredActions = []string{}
			}
			if err := idp.ActualizarUsuario(ctx, deseado); err != nil {
				return fmt.Errorf("actualizar usuario: %w", err)
			}
			res.UsuariosActualizados++
		}
	}
	for _, id := range u.LegacyUserIDs {
		res.Mapa.Usuarios = append(res.Mapa.Usuarios, MapaUsuario{LegacyUserID: id, Sub: sub})
	}

	if err := reconciliarPlataforma(ctx, idp, sub, u.Plataforma, res); err != nil {
		return err
	}
	for _, m := range u.Membresias {
		if err := reconciliarMembresia(ctx, idp, orgs[m.LegacyEmpresaID], sub, m.Roles, res); err != nil {
			return fmt.Errorf("empresa %d: %w", m.LegacyEmpresaID, err)
		}
	}
	return nil
}

func reconciliarPlataforma(ctx context.Context, idp IdP, sub string, quiere bool, res *Resultado) error {
	roles, err := idp.RolesRealm(ctx, sub)
	if err != nil {
		return err
	}
	tiene := slices.Contains(roles, PlatformAdmin)
	switch {
	case quiere && !tiene:
		if err := idp.AsignarRolRealm(ctx, sub, PlatformAdmin); err != nil {
			return fmt.Errorf("asignar %s: %w", PlatformAdmin, err)
		}
		res.PlatformAdminAsignados++
	case !quiere && tiene:
		if err := idp.QuitarRolRealm(ctx, sub, PlatformAdmin); err != nil {
			return fmt.Errorf("quitar %s: %w", PlatformAdmin, err)
		}
		res.PlatformAdminQuitados++
	}
	return nil
}

// reconciliarMembresia: miembro de la organización y, dentro de ella,
// exactamente en los grupos rol-<rol> deseados (roles por empresa, R54).
func reconciliarMembresia(ctx context.Context, idp IdP, org, sub string, roles []string, res *Resultado) error {
	miembros, err := idp.MiembrosOrganizacion(ctx, org)
	if err != nil {
		return err
	}
	if !slices.Contains(miembros, sub) {
		if err := idp.AgregarMiembro(ctx, org, sub); err != nil {
			return fmt.Errorf("agregar miembro: %w", err)
		}
		res.MembresiasAgregadas++
	}
	grupos, err := idp.GruposOrganizacion(ctx, org)
	if err != nil {
		return err
	}
	porNombre := map[string]kcadmin.Grupo{}
	for _, g := range grupos {
		porNombre[g.Name] = g
	}
	for _, rol := range roles {
		g, err := grupoRol(ctx, idp, org, rol, porNombre, res)
		if err != nil {
			return err
		}
		ms, err := idp.MiembrosGrupo(ctx, org, g.ID)
		if err != nil {
			return err
		}
		if !slices.Contains(ms, sub) {
			if err := idp.AgregarAGrupo(ctx, org, g.ID, sub); err != nil {
				return fmt.Errorf("agregar a %s: %w", g.Name, err)
			}
			res.GruposAgregados++
		}
	}
	for _, g := range grupos { // rol-* de esta organización que ya no corresponden
		if !strings.HasPrefix(g.Name, PrefijoGrupoRol) || slices.Contains(roles, strings.TrimPrefix(g.Name, PrefijoGrupoRol)) {
			continue
		}
		ms, err := idp.MiembrosGrupo(ctx, org, g.ID)
		if err != nil {
			return err
		}
		if slices.Contains(ms, sub) {
			if err := idp.QuitarDeGrupo(ctx, org, g.ID, sub); err != nil {
				return fmt.Errorf("quitar de %s: %w", g.Name, err)
			}
			res.GruposQuitados++
		}
	}
	return nil
}

// GruposIdP: lo que AsegurarGruposRol necesita del IdP.
type GruposIdP interface {
	GruposOrganizacion(ctx context.Context, org string) ([]kcadmin.Grupo, error)
	CrearGrupoOrganizacion(ctx context.Context, org, nombre string) (kcadmin.Grupo, error)
	RolesAPIGrupo(ctx context.Context, org, grupo string) ([]string, error)
	AsignarRolAPIGrupo(ctx context.Context, org, grupo, rol string) error
}

// AsegurarGruposRol: los grupos rol-<rol> de la organización, creados si
// faltan y con su rol de sisventas-api (como el alta de orgctl, 03 T9: el
// alta de usuarios de 03 T6 exige el grupo de cada rol).
func AsegurarGruposRol(ctx context.Context, idp GruposIdP, org string, roles []string, res *Resultado) error {
	grupos, err := idp.GruposOrganizacion(ctx, org)
	if err != nil {
		return err
	}
	porNombre := map[string]kcadmin.Grupo{}
	for _, g := range grupos {
		porNombre[g.Name] = g
	}
	for _, rol := range roles {
		if _, err := grupoRol(ctx, idp, org, rol, porNombre, res); err != nil {
			return err
		}
	}
	return nil
}

// grupoRol: el grupo rol-<rol> de la organización, creado si falta y con su
// rol de sisventas-api.
func grupoRol(ctx context.Context, idp GruposIdP, org, rol string, porNombre map[string]kcadmin.Grupo, res *Resultado) (kcadmin.Grupo, error) {
	nombre := PrefijoGrupoRol + rol
	g, ok := porNombre[nombre]
	if !ok {
		var err error
		g, err = idp.CrearGrupoOrganizacion(ctx, org, nombre)
		if err != nil {
			return g, fmt.Errorf("crear grupo %s: %w", nombre, err)
		}
		porNombre[nombre] = g
		res.GruposCreados++
	}
	rs, err := idp.RolesAPIGrupo(ctx, org, g.ID)
	if err != nil {
		return g, err
	}
	if !slices.Contains(rs, rol) {
		if err := idp.AsignarRolAPIGrupo(ctx, org, g.ID, rol); err != nil {
			return g, fmt.Errorf("rol %s al grupo: %w", rol, err)
		}
		res.RolesDeGrupoAsignados++
	}
	return g, nil
}
