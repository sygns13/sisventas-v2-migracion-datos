package organizacion

import (
	"context"
	"fmt"
	"slices"
	"strconv"

	"github.com/google/uuid"

	"github.com/sygns13/sisventas-v2-migracion-datos/internal/identidad"
	"github.com/sygns13/sisventas-v2-migracion-datos/internal/kcadmin"
)

// IdP: lo que el módulo usa de la Admin API (kcadmin.Cliente con
// svc-migracion). Escribe solo organizaciones y grupos rol-*; los usuarios
// los carga identidad (02 T7) antes.
type IdP interface {
	identidad.OrganizacionIdP
	identidad.GruposIdP
	BuscarUsuarioPorAtributo(ctx context.Context, clave, valor string) (*kcadmin.Usuario, error)
	MiembrosGrupo(ctx context.Context, org, grupo string) ([]string, error)
}

// Escritor: la BD destino (Destino).
type Escritor interface {
	CargarEmpresa(ctx context.Context, t Tenant, e EmpresaPlan, subs map[int64]string) (CargaEmpresa, error)
}

// Snapshots pide un OrganizacionSnapshot por tenant al servicio (gRPC
// SolicitarSnapshots con svc-migracion, R216): el payload lo arma el
// servicio y va por su outbox (ADR-015 §7).
type Snapshots interface {
	Solicitar(ctx context.Context, tenants []string) (int, error)
}

// Opciones de la carga.
type Opciones struct {
	// NuevoTenantID: tenant de una organización nueva (empresa sin usuarios,
	// que identidad no creó). nil = uuid.NewV7 (ADR-012).
	NuevoTenantID func() (uuid.UUID, error)
}

// Fallo de un elemento (la carga sigue con el resto).
type Fallo struct {
	Que    string `json:"que"`
	Motivo string `json:"motivo"`
}

// MapaEstablecimiento: almacén legado → establecimiento.
type MapaEstablecimiento struct {
	LegacyID int64  `json:"legacy_almacen_id"`
	TenantID string `json:"tenant_id"`
	ID       string `json:"establecimiento_id"`
}

// MapaUsuario: usuario legado → sub en un tenant.
type MapaUsuario struct {
	LegacyUserID int64  `json:"legacy_user_id"`
	TenantID     string `json:"tenant_id"`
	Sub          string `json:"sub"`
}

// Mapa legacy → v2 (también queda en la BD: columnas legacy_id).
type Mapa struct {
	Empresas         []identidad.MapaEmpresa `json:"empresas"`
	Establecimientos []MapaEstablecimiento   `json:"establecimientos"`
	Usuarios         []MapaUsuario           `json:"usuarios"`
}

// Resultado de la carga.
type Resultado struct {
	OrganizacionesCreadas      int     `json:"organizaciones_creadas"`
	OrganizacionesActualizadas int     `json:"organizaciones_actualizadas"`
	GruposCreados              int     `json:"grupos_creados"`
	RolesDeGrupoAsignados      int     `json:"roles_de_grupo_asignados"`
	BD                         Cambios `json:"bd"`
	SnapshotsEncolados         int     `json:"snapshots_encolados"`
	Avisos                     []Aviso `json:"avisos"`
	Fallos                     []Fallo `json:"fallos"`
	Mapa                       Mapa    `json:"-"`
}

// Cambios: escrituras en el IdP y la BD (los snapshots no cuentan: se piden
// en cada corrida).
func (r Resultado) Cambios() int {
	return r.OrganizacionesCreadas + r.OrganizacionesActualizadas + r.GruposCreados + r.RolesDeGrupoAsignados + r.BD.Total()
}

// Cargar aplica el plan. Por empresa: organización del IdP (la de identidad
// por legacy_empresa_id, o una nueva), sus 6 grupos rol-*, los sub de sus
// usuarios y la transacción del tenant en la BD. Al final, un snapshot por
// tenant cargado. Un error de un elemento va a Fallos y la carga sigue; los
// de contexto la cortan.
func Cargar(ctx context.Context, idp IdP, bd Escritor, snaps Snapshots, p Plan, op Opciones) (Resultado, error) {
	res := Resultado{Avisos: []Aviso{}, Fallos: []Fallo{},
		Mapa: Mapa{Empresas: []identidad.MapaEmpresa{}, Establecimientos: []MapaEstablecimiento{}, Usuarios: []MapaUsuario{}}}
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
	var tenants []string
	for _, e := range p.Empresas {
		que := fmt.Sprintf("empresa %d", e.LegacyID)
		t, subs, err := prepararTenant(ctx, idp, e, op, &res)
		if err != nil {
			if err := fallo(que, err); err != nil {
				return res, err
			}
			continue
		}
		for _, u := range e.Usuarios {
			if subs[u.LegacyUserID] == "" {
				if err := fallo(fmt.Sprintf("usuario %d", u.LegacyID), fmt.Errorf(
					"no está en el IdP (legacy_user_id %d): ejecute antes `task identidad`", u.LegacyUserID)); err != nil {
					return res, err
				}
			}
		}
		c, err := bd.CargarEmpresa(ctx, t, e, subs)
		if err != nil {
			if err := fallo(que, err); err != nil {
				return res, err
			}
			continue
		}
		res.BD.sumar(c.Cambios)
		res.Avisos = append(res.Avisos, c.Avisos...)
		res.Mapa.Empresas = append(res.Mapa.Empresas, identidad.MapaEmpresa{LegacyEmpresaID: e.LegacyID, TenantID: t.ID.String(), OrganizacionID: t.KCOrg})
		for _, l := range claves(c.Establecimientos) {
			res.Mapa.Establecimientos = append(res.Mapa.Establecimientos, MapaEstablecimiento{LegacyID: l, TenantID: t.ID.String(), ID: c.Establecimientos[l].String()})
		}
		for _, u := range e.Usuarios {
			if s := subs[u.LegacyUserID]; s != "" {
				res.Mapa.Usuarios = append(res.Mapa.Usuarios, MapaUsuario{LegacyUserID: u.LegacyID, TenantID: t.ID.String(), Sub: s})
			}
		}
		tenants = append(tenants, t.ID.String())
	}
	if len(tenants) > 0 {
		n, err := snaps.Solicitar(ctx, tenants)
		if err != nil {
			if err := fallo("snapshots", err); err != nil {
				return res, err
			}
		}
		res.SnapshotsEncolados = n
	}
	return res, nil
}

func prepararTenant(ctx context.Context, idp IdP, e EmpresaPlan, op Opciones, res *Resultado) (Tenant, map[int64]string, error) {
	var ir identidad.Resultado
	defer func() {
		res.OrganizacionesCreadas += ir.OrganizacionesCreadas
		res.OrganizacionesActualizadas += ir.OrganizacionesActualizadas
		res.GruposCreados += ir.GruposCreados
		res.RolesDeGrupoAsignados += ir.RolesDeGrupoAsignados
	}()
	m, err := identidad.AsegurarOrganizacion(ctx, idp, e.Organizacion, op.NuevoTenantID, &ir)
	if err != nil {
		return Tenant{}, nil, err
	}
	tid, err := uuid.Parse(m.TenantID)
	if err != nil {
		return Tenant{}, nil, fmt.Errorf("alias de la organización no es un UUID (tenant_id): %q", m.TenantID)
	}
	if err := identidad.AsegurarGruposRol(ctx, idp, m.OrganizacionID, RolesEmpresa, &ir); err != nil {
		return Tenant{}, nil, err
	}
	subs := map[int64]string{}
	for _, u := range e.Usuarios {
		if _, ok := subs[u.LegacyUserID]; ok {
			continue
		}
		ku, err := idp.BuscarUsuarioPorAtributo(ctx, identidad.AttrLegacyUser, strconv.FormatInt(u.LegacyUserID, 10))
		if err != nil {
			return Tenant{}, nil, err
		}
		if ku != nil {
			subs[u.LegacyUserID] = ku.ID
		} else {
			subs[u.LegacyUserID] = ""
		}
	}
	return Tenant{ID: tid, KCOrg: m.OrganizacionID}, subs, nil
}

// rolesEnOrganizacion: sub → roles (grupos rol-* de la organización).
func rolesEnOrganizacion(ctx context.Context, idp LectorIdP, org string) (map[string][]string, error) {
	gs, err := idp.GruposOrganizacion(ctx, org)
	if err != nil {
		return nil, err
	}
	out := map[string][]string{}
	for _, g := range gs {
		rol, ok := cortarPrefijo(g.Name, identidad.PrefijoGrupoRol)
		if !ok {
			continue
		}
		ms, err := idp.MiembrosGrupo(ctx, org, g.ID)
		if err != nil {
			return nil, err
		}
		for _, s := range ms {
			out[s] = append(out[s], rol)
		}
	}
	for s := range out {
		slices.Sort(out[s])
	}
	return out, nil
}

func cortarPrefijo(s, p string) (string, bool) {
	if len(s) > len(p) && s[:len(p)] == p {
		return s[len(p):], true
	}
	return "", false
}
