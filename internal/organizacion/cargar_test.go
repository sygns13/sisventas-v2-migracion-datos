package organizacion

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sygns13/sisventas-v2-migracion-datos/internal/identidad"
	"github.com/sygns13/sisventas-v2-migracion-datos/internal/kcadmin"
)

// idpMem: doble del IdP (organizaciones, grupos con miembros y roles,
// usuarios por legacy_user_id).
type idpMem struct {
	orgs     map[string]*kcadmin.Organizacion // id → org
	grupos   map[string][]kcadmin.Grupo       // org → grupos
	miembros map[string][]string              // grupo → subs
	roles    map[string][]string              // grupo → roles API
	usuarios map[string]*kcadmin.Usuario      // legacy_user_id → usuario
	errOrg   error
	n        int
}

func nuevoIdP() *idpMem {
	return &idpMem{orgs: map[string]*kcadmin.Organizacion{}, grupos: map[string][]kcadmin.Grupo{},
		miembros: map[string][]string{}, roles: map[string][]string{}, usuarios: map[string]*kcadmin.Usuario{}}
}

func (m *idpMem) id(p string) string { m.n++; return fmt.Sprintf("%s-%d", p, m.n) }

func (m *idpMem) BuscarOrganizacionPorAtributo(_ context.Context, clave, valor string) (*kcadmin.Organizacion, error) {
	if m.errOrg != nil {
		return nil, m.errOrg
	}
	for _, o := range m.orgs {
		if slices.Equal(o.Attributes[clave], []string{valor}) {
			c := *o
			return &c, nil
		}
	}
	return nil, nil
}

func (m *idpMem) CrearOrganizacion(_ context.Context, o kcadmin.Organizacion) (string, error) {
	o.ID = m.id("org")
	m.orgs[o.ID] = &o
	return o.ID, nil
}

func (m *idpMem) ActualizarOrganizacion(_ context.Context, o kcadmin.Organizacion) error {
	m.orgs[o.ID] = &o
	return nil
}

func (m *idpMem) GruposOrganizacion(_ context.Context, org string) ([]kcadmin.Grupo, error) {
	return slices.Clone(m.grupos[org]), nil
}

func (m *idpMem) CrearGrupoOrganizacion(_ context.Context, org, nombre string) (kcadmin.Grupo, error) {
	g := kcadmin.Grupo{ID: m.id("g"), Name: nombre}
	m.grupos[org] = append(m.grupos[org], g)
	return g, nil
}

func (m *idpMem) RolesAPIGrupo(_ context.Context, _, g string) ([]string, error) {
	return m.roles[g], nil
}

func (m *idpMem) AsignarRolAPIGrupo(_ context.Context, _, g, rol string) error {
	m.roles[g] = append(m.roles[g], rol)
	return nil
}

func (m *idpMem) MiembrosGrupo(_ context.Context, _, g string) ([]string, error) {
	return m.miembros[g], nil
}

func (m *idpMem) BuscarUsuarioPorAtributo(_ context.Context, _, valor string) (*kcadmin.Usuario, error) {
	return m.usuarios[valor], nil
}

// agregar: usuario en el IdP, miembro de los grupos rol-* de org.
func (m *idpMem) agregar(org, legacy, sub string, enabled bool, roles ...string) {
	m.usuarios[legacy] = &kcadmin.Usuario{ID: sub, Enabled: enabled}
	for _, r := range roles {
		for _, g := range m.grupos[org] {
			if g.Name == identidad.PrefijoGrupoRol+r {
				m.miembros[g.ID] = append(m.miembros[g.ID], sub)
			}
		}
	}
}

type escritorMem struct {
	llamadas []Tenant
	subs     []map[int64]string
	err      map[int64]error
}

func (e *escritorMem) CargarEmpresa(_ context.Context, t Tenant, ep EmpresaPlan, subs map[int64]string) (CargaEmpresa, error) {
	if err := e.err[ep.LegacyID]; err != nil {
		return CargaEmpresa{}, err
	}
	e.llamadas = append(e.llamadas, t)
	e.subs = append(e.subs, subs)
	c := CargaEmpresa{Establecimientos: map[int64]uuid.UUID{}, Cambios: Cambios{EmpresasCreadas: 1}}
	for _, s := range ep.Establecimientos {
		c.Establecimientos[s.LegacyID] = uuid.New()
	}
	return c, nil
}

type snapsMem struct {
	tenants []string
	err     error
}

func (s *snapsMem) Solicitar(_ context.Context, ts []string) (int, error) {
	s.tenants = ts
	return len(ts), s.err
}

func tenantFijo(n int) func() (uuid.UUID, error) {
	return func() (uuid.UUID, error) { return uuid.MustParse(fmt.Sprintf("0193a1c0-0000-7000-8000-%012d", n)), nil }
}

// orgIdentidad: la organización que ya creó identidad para la empresa 1.
func orgIdentidad(m *idpMem) string {
	id, _ := m.CrearOrganizacion(context.Background(), kcadmin.Organizacion{
		Alias: "0193a1c0-0000-7000-8000-000000000001", Name: "Empreza Prueba 1", Enabled: true,
		Attributes: map[string][]string{identidad.AttrLegacyEmpresa: {"1"}, identidad.AttrRUC: {"10473316400"},
			identidad.AttrMFAEmpresa: {"false"}},
	})
	return id
}

func TestCargar(t *testing.T) {
	p := Planificar(datosPrueba(), catalogoPrueba(), hoy)
	idp := nuevoIdP()
	org := orgIdentidad(idp)
	for _, l := range []string{"2", "4", "7", "8"} { // el 9 falta: identidad no corrió para él
		idp.usuarios[l] = &kcadmin.Usuario{ID: "sub-" + l, Enabled: true}
	}
	bd, snaps := &escritorMem{}, &snapsMem{}
	res, err := Cargar(t.Context(), idp, bd, snaps, p, Opciones{NuevoTenantID: tenantFijo(4)})
	if err != nil {
		t.Fatal(err)
	}
	// Empresa 1 usa la organización de identidad; la 4 (sin usuarios) recibe una nueva.
	if len(bd.llamadas) != 2 || bd.llamadas[0].KCOrg != org || bd.llamadas[0].ID.String() != "0193a1c0-0000-7000-8000-000000000001" ||
		bd.llamadas[1].ID.String() != "0193a1c0-0000-7000-8000-000000000004" {
		t.Fatalf("llamadas: %+v", bd.llamadas)
	}
	if res.OrganizacionesCreadas != 1 || res.GruposCreados != 12 || res.RolesDeGrupoAsignados != 12 {
		t.Errorf("IdP: %+v", res)
	}
	if bd.subs[0][2] != "sub-2" || bd.subs[0][9] != "" {
		t.Errorf("subs: %+v", bd.subs[0])
	}
	if len(res.Fallos) != 1 || !strings.Contains(res.Fallos[0].Motivo, "task identidad") || res.Fallos[0].Que != "usuario 9" {
		t.Errorf("fallos: %+v", res.Fallos)
	}
	if !slices.Equal(snaps.tenants, []string{bd.llamadas[0].ID.String(), bd.llamadas[1].ID.String()}) || res.SnapshotsEncolados != 2 {
		t.Errorf("snapshots: %v %d", snaps.tenants, res.SnapshotsEncolados)
	}
	if len(res.Mapa.Empresas) != 2 || len(res.Mapa.Establecimientos) != 4 || len(res.Mapa.Usuarios) != 4 {
		t.Errorf("mapa: %+v", res.Mapa)
	}
	if res.Cambios() != 1+12+12+2 {
		t.Errorf("cambios = %d", res.Cambios())
	}

	// Reejecución: el IdP ya está (sin cambios en él).
	res2, err := Cargar(t.Context(), idp, &escritorMem{}, snaps, p, Opciones{NuevoTenantID: tenantFijo(5)})
	if err != nil {
		t.Fatal(err)
	}
	if res2.OrganizacionesCreadas+res2.OrganizacionesActualizadas+res2.GruposCreados+res2.RolesDeGrupoAsignados != 0 {
		t.Errorf("reejecución con cambios en el IdP: %+v", res2)
	}
}

func TestCargar_Fallos(t *testing.T) {
	p := Planificar(datosPrueba(), catalogoPrueba(), hoy)
	idp := nuevoIdP()
	orgIdentidad(idp)
	bd := &escritorMem{err: map[int64]error{1: errors.New("violación única")}}
	snaps := &snapsMem{err: errors.New("Unavailable")}
	res, err := Cargar(t.Context(), idp, bd, snaps, p, Opciones{NuevoTenantID: tenantFijo(4)})
	if err != nil {
		t.Fatal(err)
	}
	var ques []string
	for _, f := range res.Fallos {
		ques = append(ques, f.Que)
	}
	// La empresa 1 falla en la BD (la 4 sigue) y los snapshots fallan.
	if !slices.Contains(ques, "empresa 1") || !slices.Contains(ques, "snapshots") || len(bd.llamadas) != 1 {
		t.Errorf("fallos: %v llamadas %d", ques, len(bd.llamadas))
	}

	idp.errOrg = errors.New("503")
	res, err = Cargar(t.Context(), idp, &escritorMem{}, snaps, p, Opciones{})
	if err != nil || len(res.Fallos) != 2 || res.SnapshotsEncolados != 0 {
		t.Errorf("IdP caído: %v %+v", err, res.Fallos)
	}

	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	idp.errOrg = context.Canceled
	if _, err := Cargar(ctx, idp, &escritorMem{}, snaps, p, Opciones{}); !errors.Is(err, context.Canceled) {
		t.Errorf("cancelado: %v", err)
	}
}

// lectorMem: doble de la BD para Verificar.
type lectorMem map[uuid.UUID]EstadoTenant

func (l lectorMem) Estado(_ context.Context, tid uuid.UUID) (EstadoTenant, error) { return l[tid], nil }

func escenarioVerde(t *testing.T) (Plan, *idpMem, lectorMem) {
	t.Helper()
	p := Planificar(datosPrueba(), catalogoPrueba(), hoy)
	idp := nuevoIdP()
	org := orgIdentidad(idp)
	if err := identidad.AsegurarGruposRol(t.Context(), idp, org, RolesEmpresa, &identidad.Resultado{}); err != nil {
		t.Fatal(err)
	}
	id4, _ := idp.CrearOrganizacion(t.Context(), kcadmin.Organizacion{Alias: "0193a1c0-0000-7000-8000-000000000004",
		Attributes: map[string][]string{identidad.AttrLegacyEmpresa: {"4"}}})
	_ = id4
	l := lectorMem{}
	st := EstadoTenant{Existe: true, RUC: "10473316400", Ubigeo: "020101", UbigeoExiste: true, Establecimientos: map[int64]bool{},
		IGVPredeterminadas: 1, Snapshots: 1}
	for _, e := range p.Empresas[0].Establecimientos {
		st.Establecimientos[e.LegacyID] = true
	}
	for _, u := range p.Empresas[0].Usuarios {
		sub := fmt.Sprintf("sub-%d", u.LegacyUserID)
		idp.agregar(org, fmt.Sprint(u.LegacyUserID), sub, u.Estado == EstadoActivo, u.Roles...)
		legacy := u.LegacyID
		roles := slices.Clone(u.Roles)
		slices.Sort(roles)
		st.Usuarios = append(st.Usuarios, UsuarioV2{ID: sub, LegacyID: &legacy, Roles: roles, Estado: u.Estado})
	}
	l[uuid.MustParse("0193a1c0-0000-7000-8000-000000000001")] = st
	l[uuid.MustParse("0193a1c0-0000-7000-8000-000000000004")] = EstadoTenant{Existe: true, RUC: "20600000005", Ubigeo: "050202",
		UbigeoExiste: true, Establecimientos: map[int64]bool{}, IGVPredeterminadas: 1, Snapshots: 2, SinPublicar: 1}
	return p, idp, l
}

func chequeo(v Verificacion, nombre string) Chequeo {
	for _, c := range v.Chequeos {
		if c.Nombre == nombre {
			return c
		}
	}
	return Chequeo{}
}

func TestVerificar_Verde(t *testing.T) {
	p, idp, l := escenarioVerde(t)
	v, err := Verificar(t.Context(), idp, l, p)
	if err != nil {
		t.Fatal(err)
	}
	if !v.OK || len(v.Chequeos) != 7 {
		for _, c := range v.Chequeos {
			t.Logf("%v %s %v", c.OK, c.Nombre, c.Detalle)
		}
		t.Fatal("debía salir en verde con los 7 chequeos")
	}
}

func TestVerificar_Rojo(t *testing.T) {
	casos := map[string]struct {
		romper  func(p *Plan, idp *idpMem, l lectorMem)
		chequeo string
	}{
		"rol distinto en el IdP": {func(_ *Plan, idp *idpMem, _ lectorMem) {
			for g, ms := range idp.miembros {
				idp.miembros[g] = slices.DeleteFunc(ms, func(s string) bool { return s == "sub-2" })
			}
		}, ChequeoUsuariosIdP},
		"usuario deshabilitado en el IdP": {func(_ *Plan, idp *idpMem, _ lectorMem) { idp.usuarios["2"].Enabled = false }, ChequeoUsuariosIdP},
		"sin IGV": {func(_ *Plan, _ *idpMem, l lectorMem) {
			k := uuid.MustParse("0193a1c0-0000-7000-8000-000000000004")
			st := l[k]
			st.IGVPredeterminadas = 0
			l[k] = st
		}, ChequeoIGV},
		"sin snapshot": {func(_ *Plan, _ *idpMem, l lectorMem) {
			k := uuid.MustParse("0193a1c0-0000-7000-8000-000000000001")
			st := l[k]
			st.Snapshots = 0
			l[k] = st
		}, ChequeoSnapshots},
		"ubigeo inexistente": {func(_ *Plan, _ *idpMem, l lectorMem) {
			k := uuid.MustParse("0193a1c0-0000-7000-8000-000000000001")
			l[k].Establecimientos[1] = false
		}, ChequeoUbigeoEst},
		"RUC inválido en la BD": {func(_ *Plan, _ *idpMem, l lectorMem) {
			k := uuid.MustParse("0193a1c0-0000-7000-8000-000000000004")
			st := l[k]
			st.RUC = "20600000001"
			l[k] = st
		}, ChequeoEmpresas},
		"falta un establecimiento": {func(_ *Plan, _ *idpMem, l lectorMem) {
			delete(l[uuid.MustParse("0193a1c0-0000-7000-8000-000000000001")].Establecimientos, 2)
		}, ChequeoConteos},
		"tenant sin cargar": {func(_ *Plan, _ *idpMem, l lectorMem) {
			delete(l, uuid.MustParse("0193a1c0-0000-7000-8000-000000000004"))
		}, ChequeoConteos},
		"exclusión sin motivo": {func(p *Plan, _ *idpMem, _ lectorMem) { p.Excluidos[0].Motivo = "" }, ChequeoExclusiones},
	}
	for nombre, c := range casos {
		t.Run(nombre, func(t *testing.T) {
			p, idp, l := escenarioVerde(t)
			c.romper(&p, idp, l)
			v, err := Verificar(t.Context(), idp, l, p)
			if err != nil {
				t.Fatal(err)
			}
			if v.OK || chequeo(v, c.chequeo).OK {
				t.Fatalf("%s debía fallar: %+v", c.chequeo, chequeo(v, c.chequeo))
			}
		})
	}
}
