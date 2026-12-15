package identidad

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sygns13/sisventas-v2-migracion-datos/internal/kcadmin"
)

// idpFalso: IdP en memoria con la semántica de la Admin API que usa Cargar.
type idpFalso struct {
	orgs       map[string]*kcadmin.Organizacion
	miembros   map[string][]string           // org → usuarios
	grupos     map[string][]kcadmin.Grupo    // org → grupos
	rolesG     map[string][]string           // grupo → roles sisventas-api
	miembrosG  map[string][]string           // grupo → usuarios
	usuarios   map[string]*kcadmin.Usuario   // id → usuario
	clave      map[string]kcadmin.Credencial // id → credencial al crear
	realm      map[string][]string           // id → roles de realm
	escrituras int
	fallarEn   string // nombre del método que falla
	n          int
}

func nuevoIdP() *idpFalso {
	return &idpFalso{orgs: map[string]*kcadmin.Organizacion{}, miembros: map[string][]string{}, grupos: map[string][]kcadmin.Grupo{},
		rolesG: map[string][]string{}, miembrosG: map[string][]string{}, usuarios: map[string]*kcadmin.Usuario{},
		clave: map[string]kcadmin.Credencial{}, realm: map[string][]string{}}
}

var errFalso = errors.New("falla simulada")

func (f *idpFalso) id(p string) string { f.n++; return fmt.Sprintf("%s-%d", p, f.n) }
func (f *idpFalso) escribe(m string) error {
	if f.fallarEn == m {
		return errFalso
	}
	f.escrituras++
	return nil
}

func (f *idpFalso) BuscarOrganizacionPorAtributo(_ context.Context, k, v string) (*kcadmin.Organizacion, error) {
	for _, o := range f.orgs {
		if slices.Equal(o.Attributes[k], []string{v}) {
			c := *o
			c.Attributes = maps.Clone(o.Attributes)
			return &c, nil
		}
	}
	return nil, nil
}
func (f *idpFalso) CrearOrganizacion(_ context.Context, o kcadmin.Organizacion) (string, error) {
	if err := f.escribe("CrearOrganizacion"); err != nil {
		return "", err
	}
	for _, x := range f.orgs {
		if x.Name == o.Name || x.Alias == o.Alias {
			return "", kcadmin.ErrConflicto
		}
	}
	o.ID = f.id("org")
	f.orgs[o.ID] = &o
	return o.ID, nil
}
func (f *idpFalso) ActualizarOrganizacion(_ context.Context, o kcadmin.Organizacion) error {
	if err := f.escribe("ActualizarOrganizacion"); err != nil {
		return err
	}
	f.orgs[o.ID] = &o
	return nil
}
func (f *idpFalso) MiembrosOrganizacion(_ context.Context, org string) ([]string, error) {
	return slices.Clone(f.miembros[org]), nil
}
func (f *idpFalso) AgregarMiembro(_ context.Context, org, u string) error {
	if err := f.escribe("AgregarMiembro"); err != nil {
		return err
	}
	f.miembros[org] = append(f.miembros[org], u)
	return nil
}
func (f *idpFalso) GruposOrganizacion(_ context.Context, org string) ([]kcadmin.Grupo, error) {
	return slices.Clone(f.grupos[org]), nil
}
func (f *idpFalso) CrearGrupoOrganizacion(_ context.Context, org, n string) (kcadmin.Grupo, error) {
	if err := f.escribe("CrearGrupoOrganizacion"); err != nil {
		return kcadmin.Grupo{}, err
	}
	g := kcadmin.Grupo{ID: f.id("grp"), Name: n}
	f.grupos[org] = append(f.grupos[org], g)
	return g, nil
}
func (f *idpFalso) RolesAPIGrupo(_ context.Context, _, g string) ([]string, error) {
	return slices.Clone(f.rolesG[g]), nil
}
func (f *idpFalso) AsignarRolAPIGrupo(_ context.Context, _, g, r string) error {
	if err := f.escribe("AsignarRolAPIGrupo"); err != nil {
		return err
	}
	f.rolesG[g] = append(f.rolesG[g], r)
	return nil
}
func (f *idpFalso) MiembrosGrupo(_ context.Context, _, g string) ([]string, error) {
	return slices.Clone(f.miembrosG[g]), nil
}
func (f *idpFalso) AgregarAGrupo(_ context.Context, _, g, u string) error {
	if err := f.escribe("AgregarAGrupo"); err != nil {
		return err
	}
	f.miembrosG[g] = append(f.miembrosG[g], u)
	return nil
}
func (f *idpFalso) QuitarDeGrupo(_ context.Context, _, g, u string) error {
	if err := f.escribe("QuitarDeGrupo"); err != nil {
		return err
	}
	f.miembrosG[g] = slices.DeleteFunc(f.miembrosG[g], func(x string) bool { return x == u })
	return nil
}
func (f *idpFalso) BuscarUsuarioPorAtributo(_ context.Context, k, v string) (*kcadmin.Usuario, error) {
	for _, u := range f.usuarios {
		if slices.Equal(u.Attributes[k], []string{v}) {
			c := *u
			c.Attributes = maps.Clone(u.Attributes)
			return &c, nil
		}
	}
	return nil, nil
}
func (f *idpFalso) BuscarUsuarioPorEmail(_ context.Context, e string) (*kcadmin.Usuario, error) {
	for _, u := range f.usuarios {
		if strings.EqualFold(u.Email, e) {
			c := *u
			return &c, nil
		}
	}
	return nil, nil
}
func (f *idpFalso) CrearUsuario(_ context.Context, u kcadmin.Usuario) (string, error) {
	if err := f.escribe("CrearUsuario"); err != nil {
		return "", err
	}
	u.ID = f.id("usr")
	if len(u.Credentials) == 1 {
		f.clave[u.ID] = u.Credentials[0]
	}
	u.Credentials = nil
	f.usuarios[u.ID] = &u
	return u.ID, nil
}
func (f *idpFalso) ActualizarUsuario(_ context.Context, u kcadmin.Usuario) error {
	if err := f.escribe("ActualizarUsuario"); err != nil {
		return err
	}
	if u.Credentials != nil {
		return errors.New("la actualización no debe llevar credenciales")
	}
	f.usuarios[u.ID] = &u
	return nil
}
func (f *idpFalso) RolesRealm(_ context.Context, u string) ([]string, error) {
	return slices.Clone(f.realm[u]), nil
}
func (f *idpFalso) AsignarRolRealm(_ context.Context, u, r string) error {
	if err := f.escribe("AsignarRolRealm"); err != nil {
		return err
	}
	f.realm[u] = append(f.realm[u], r)
	return nil
}
func (f *idpFalso) QuitarRolRealm(_ context.Context, u, r string) error {
	if err := f.escribe("QuitarRolRealm"); err != nil {
		return err
	}
	f.realm[u] = slices.DeleteFunc(f.realm[u], func(x string) bool { return x == r })
	return nil
}

func (f *idpFalso) grupoDe(org, nombre string) string {
	for _, g := range f.grupos[org] {
		if g.Name == nombre {
			return g.ID
		}
	}
	return ""
}

const claveOK = "123" // corta a propósito: va con hash, sin la política del realm (R148)

func opciones() Opciones {
	return Opciones{ClavePrueba: claveOK, NuevoTenantID: uuid.NewV7}
}

func TestCargar_CreaYEsIdempotente(t *testing.T) {
	ctx := context.Background()
	d := datosSnapshot()
	d.Usuarios = append(d.Usuarios, usuario(29, "d@x.test", 7, i64(1)), usuario(30, "D@x.test", 8, i64(1)))
	p := Planificar(d)
	f := nuevoIdP()

	r, err := Cargar(ctx, f, p, opciones())
	if err != nil || len(r.Fallos) != 0 {
		t.Fatalf("carga: %v %+v", err, r.Fallos)
	}
	if r.OrganizacionesCreadas != 1 || r.UsuariosCreados != 7 || r.PlatformAdminAsignados != 2 || r.MembresiasAgregadas != 5 {
		t.Errorf("resultado = %+v", r)
	}
	// grupos: owner, almacenero, admin, vendedor, cajero
	if r.GruposCreados != 5 || r.RolesDeGrupoAsignados != 5 || r.GruposAgregados != 6 {
		t.Errorf("grupos = %+v", r)
	}
	if len(r.Mapa.Empresas) != 1 || len(r.Mapa.Usuarios) != 8 {
		t.Fatalf("mapa = %+v", r.Mapa)
	}
	org := r.Mapa.Empresas[0]
	tenant, err := uuid.Parse(org.TenantID)
	if err != nil || tenant.Version() != 7 || f.orgs[org.OrganizacionID].Alias != org.TenantID {
		t.Errorf("tenant_id = %q (UUIDv7 = alias, R149)", org.TenantID)
	}
	o := f.orgs[org.OrganizacionID]
	if o.Name != "Empresa Uno S.A.C." || !slices.Equal(o.Attributes[AttrLegacyEmpresa], []string{"1"}) ||
		!slices.Equal(o.Attributes[AttrRUC], []string{"20000000001"}) || !slices.Equal(o.Attributes[AttrMFAEmpresa], []string{"false"}) {
		t.Errorf("organización = %+v", o)
	}

	subs := map[int64]string{}
	for _, m := range r.Mapa.Usuarios {
		subs[m.LegacyUserID] = m.Sub
	}
	if subs[29] != subs[30] || subs[29] == "" {
		t.Errorf("fusionados con sub distinto: %v", subs)
	}
	u8 := f.usuarios[subs[8]]
	if u8.Username != u8.Email || !u8.Enabled || !u8.EmailVerified || len(u8.RequiredActions) != 0 ||
		!slices.Equal(u8.Attributes[AttrLegacyUser], []string{"8"}) || !slices.Equal(u8.Attributes[AttrMFA], []string{"false"}) {
		t.Errorf("usuario 8 = %+v", u8)
	}
	for id, sub := range subs {
		if c := f.clave[sub]; c.Value != "" || !kcadmin.ComprobarCredencial(c, claveOK) {
			t.Errorf("usuario %d sin la clave de prueba", id)
		}
	}
	if !slices.Contains(f.realm[subs[1]], PlatformAdmin) || !slices.Contains(f.realm[subs[3]], PlatformAdmin) ||
		slices.Contains(f.realm[subs[8]], PlatformAdmin) {
		t.Errorf("platform-admin = %v", f.realm)
	}
	if !slices.Contains(f.miembrosG[f.grupoDe(org.OrganizacionID, "rol-cajero")], subs[29]) ||
		!slices.Contains(f.miembrosG[f.grupoDe(org.OrganizacionID, "rol-vendedor")], subs[29]) {
		t.Error("el fusionado no quedó en rol-cajero y rol-vendedor")
	}
	if !slices.Equal(f.rolesG[f.grupoDe(org.OrganizacionID, "rol-vendedor")], []string{"vendedor"}) {
		t.Error("rol-vendedor sin su rol de sisventas-api")
	}

	antes := f.escrituras
	r2, err := Cargar(ctx, f, p, opciones())
	if err != nil || len(r2.Fallos) != 0 || r2.Cambios() != 0 || f.escrituras != antes {
		t.Fatalf("reejecución: err=%v cambios=%d fallos=%v", err, r2.Cambios(), r2.Fallos)
	}
	if !slices.Equal(ordenMapa(r2.Mapa), ordenMapa(r.Mapa)) {
		t.Error("la reejecución cambió el mapa")
	}
}

func ordenMapa(m Mapa) []string {
	var s []string
	for _, e := range m.Empresas {
		s = append(s, fmt.Sprint(e))
	}
	for _, u := range m.Usuarios {
		s = append(s, fmt.Sprint(u))
	}
	slices.Sort(s)
	return s
}

func TestCargar_Reconcilia(t *testing.T) {
	ctx := context.Background()
	f := nuevoIdP()
	d := datosSnapshot()
	if _, err := Cargar(ctx, f, Planificar(d), opciones()); err != nil {
		t.Fatal(err)
	}
	// Cambios en el legado: el 8 pasa de vendedor a cajero, el 7 se desactiva y cambia de apellido,
	// el 1 deja de ser plataforma (pasa a empresa); la empresa cambia de razón social.
	d.Usuarios[5].TipoUserID = 8
	d.Usuarios[4].Activo = i(0)
	d.Usuarios[4].TienePerfil, d.Usuarios[4].Nombres, d.Usuarios[4].ApellidoPaterno = true, "Juan", "Nuevo"
	d.Usuarios[0].TipoUserID, d.Usuarios[0].EmpresaID = 10, i64(1)
	d.Empresas[0].RazonSocial = "Empresa Uno Renombrada"
	p := Planificar(d)
	r, err := Cargar(ctx, f, p, opciones())
	if err != nil || len(r.Fallos) != 0 {
		t.Fatalf("%v %v", err, r.Fallos)
	}
	if r.OrganizacionesActualizadas != 1 || r.UsuariosActualizados != 1 || r.GruposQuitados != 1 ||
		r.PlatformAdminQuitados != 1 || r.UsuariosCreados != 0 || r.MembresiasAgregadas != 1 {
		t.Errorf("reconciliación = %+v", r)
	}
	sub8 := ""
	for _, m := range r.Mapa.Usuarios {
		if m.LegacyUserID == 8 {
			sub8 = m.Sub
		}
	}
	org := r.Mapa.Empresas[0].OrganizacionID
	if slices.Contains(f.miembrosG[f.grupoDe(org, "rol-vendedor")], sub8) || !slices.Contains(f.miembrosG[f.grupoDe(org, "rol-cajero")], sub8) {
		t.Error("el 8 no pasó de rol-vendedor a rol-cajero")
	}
	if f.orgs[org].Name != "Empresa Uno Renombrada" {
		t.Error("no se renombró la organización")
	}
	if r2, _ := Cargar(ctx, f, p, opciones()); r2.Cambios() != 0 {
		t.Errorf("segunda pasada con cambios: %+v", r2)
	}
}

func TestCargar_ConflictoDeEmail(t *testing.T) {
	ctx := context.Background()
	f := nuevoIdP()
	// Usuario del IdP con el mismo email pero sin legacy_user_id (p. ej. de la semilla)
	f.usuarios["ajeno"] = &kcadmin.Usuario{ID: "ajeno", Email: "qwer@x.test", Username: "qwer@x.test"}
	r, err := Cargar(ctx, f, Planificar(datosSnapshot()), opciones())
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Fallos) != 1 || !strings.Contains(r.Fallos[0].Motivo, ErrConflictoEmail.Error()) || r.Fallos[0].Que != "usuario 8" {
		t.Fatalf("fallos = %+v", r.Fallos)
	}
	if r.UsuariosCreados != 5 || f.usuarios["ajeno"].Attributes != nil {
		t.Errorf("tocó al usuario ajeno o no siguió con el resto: %+v", r)
	}
}

func TestCargar_FallaDeOrganizacion(t *testing.T) {
	f := nuevoIdP()
	f.fallarEn = "CrearOrganizacion"
	r, err := Cargar(context.Background(), f, Planificar(datosSnapshot()), opciones())
	if err != nil {
		t.Fatal(err)
	}
	// empresa 1 + sus 4 usuarios fallan; los 2 platform-admin se cargan
	if len(r.Fallos) != 5 || r.UsuariosCreados != 2 {
		t.Errorf("fallos = %d %+v, creados = %d", len(r.Fallos), r.Fallos, r.UsuariosCreados)
	}
}

func TestCargar_SinClave(t *testing.T) {
	_, err := Cargar(context.Background(), nuevoIdP(), Planificar(datosSnapshot()), Opciones{})
	if err == nil || !strings.Contains(err.Error(), "clave") {
		t.Fatalf("err = %v", err)
	}
}

func TestCargar_ContextoCancelado(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	f := nuevoIdP()
	f.fallarEn = "CrearOrganizacion"
	_, err := Cargar(ctx, f, Planificar(datosSnapshot()), opciones())
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v", err)
	}
}
