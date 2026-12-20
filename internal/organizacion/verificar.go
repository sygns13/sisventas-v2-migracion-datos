package organizacion

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/google/uuid"

	"github.com/sygns13/sisventas-v2-libs-go/peru"

	"github.com/sygns13/sisventas-v2-migracion-datos/internal/identidad"
	"github.com/sygns13/sisventas-v2-migracion-datos/internal/kcadmin"
)

// Lector: lectura de un tenant de la BD destino (Destino.Estado).
type Lector interface {
	Estado(ctx context.Context, tid uuid.UUID) (EstadoTenant, error)
}

// LectorIdP: lecturas del IdP para la verificación.
type LectorIdP interface {
	BuscarOrganizacionPorAtributo(ctx context.Context, clave, valor string) (*kcadmin.Organizacion, error)
	GruposOrganizacion(ctx context.Context, org string) ([]kcadmin.Grupo, error)
	MiembrosGrupo(ctx context.Context, org, grupo string) ([]string, error)
	BuscarUsuarioPorAtributo(ctx context.Context, clave, valor string) (*kcadmin.Usuario, error)
}

// Nombres de los chequeos (design §8, "Verificación automática").
const (
	ChequeoConteos     = "conteos por tabla (legado = migradas + excluidas; v2 = migradas)"
	ChequeoEmpresas    = "empresas con RUC y ubigeo válidos"
	ChequeoUbigeoEst   = "establecimientos con ubigeo existente"
	ChequeoUsuariosIdP = "usuarios migrados en el IdP con los mismos roles y estado"
	ChequeoIGV         = "una tasa IGV predeterminada vigente por tenant"
	ChequeoSnapshots   = "OrganizacionSnapshot por tenant (posterior al último cambio)"
	ChequeoExclusiones = "exclusiones con motivo"
)

// Chequeo: un criterio con su detalle (las diferencias, si las hay).
type Chequeo struct {
	Nombre  string   `json:"nombre"`
	OK      bool     `json:"ok"`
	Detalle []string `json:"detalle"`
}

// Verificacion: informe de --verificar. OK solo si todos los chequeos lo son.
type Verificacion struct {
	OK       bool      `json:"ok"`
	Chequeos []Chequeo `json:"chequeos"`
}

type verificador struct {
	orden []string
	por   map[string]*Chequeo
}

func (v *verificador) chequeo(nombre string) *Chequeo {
	if c, ok := v.por[nombre]; ok {
		return c
	}
	c := &Chequeo{Nombre: nombre, OK: true, Detalle: []string{}}
	v.por[nombre] = c
	v.orden = append(v.orden, nombre)
	return c
}

func (v *verificador) mal(nombre, format string, args ...any) {
	c := v.chequeo(nombre)
	c.OK = false
	c.Detalle = append(c.Detalle, fmt.Sprintf(format, args...))
}

func (v *verificador) bien(nombre, format string, args ...any) {
	c := v.chequeo(nombre)
	c.Detalle = append(c.Detalle, fmt.Sprintf(format, args...))
}

// Verificar compara el plan con la BD destino y el IdP (solo lecturas). Un
// error de E/S corta la verificación (no se da por buena).
func Verificar(ctx context.Context, idp LectorIdP, bd Lector, p Plan) (Verificacion, error) {
	v := &verificador{por: map[string]*Chequeo{}}
	for _, n := range []string{ChequeoConteos, ChequeoExclusiones, ChequeoEmpresas, ChequeoUbigeoEst, ChequeoUsuariosIdP, ChequeoIGV, ChequeoSnapshots} {
		v.chequeo(n)
	}

	// Conteos del legado (el plan los cuadra por construcción; se informan).
	tablas := make([]string, 0, len(p.Conteos))
	for t := range p.Conteos {
		tablas = append(tablas, t)
	}
	slices.Sort(tablas)
	for _, t := range tablas {
		c := p.Conteos[t]
		f := v.bien
		if c.Leidas != c.Migradas+c.Excluidas {
			f = v.mal
		}
		f(ChequeoConteos, "%s: legado %d = %d migradas + %d excluidas", t, c.Leidas, c.Migradas, c.Excluidas)
	}
	porTabla := map[string]int{}
	for _, x := range p.Excluidos {
		porTabla[x.Tabla]++
		if strings.TrimSpace(x.Motivo) == "" {
			v.mal(ChequeoExclusiones, "%s %s sin motivo", x.Tabla, x.LegacyID)
		}
	}
	for _, t := range tablas {
		if t == TablaUsuarios || t == TablaPerfiles || t == TablaConfigs || t == TablaTiposDocumento || t == TablaEmpresas || t == TablaAlmacenes {
			if porTabla[t] != p.Conteos[t].Excluidas {
				v.mal(ChequeoExclusiones, "%s: %d excluidas pero %d listadas", t, p.Conteos[t].Excluidas, porTabla[t])
			}
		}
	}
	v.bien(ChequeoExclusiones, "%d filas excluidas, todas con motivo", len(p.Excluidos))

	v2Emp, v2Est, v2Usr := 0, 0, 0
	planEst, planUsr := 0, 0
	for _, e := range p.Empresas {
		planEst += len(e.Establecimientos)
		planUsr += len(e.Usuarios)
		nombre := fmt.Sprintf("empresa %d", e.LegacyID)
		org, err := idp.BuscarOrganizacionPorAtributo(ctx, identidad.AttrLegacyEmpresa, strconv.FormatInt(e.LegacyID, 10))
		if err != nil {
			return Verificacion{}, err
		}
		if org == nil {
			v.mal(ChequeoConteos, "%s: sin organización en el IdP", nombre)
			continue
		}
		tid, err := uuid.Parse(org.Alias)
		if err != nil {
			v.mal(ChequeoConteos, "%s: alias %q no es un tenant_id", nombre, org.Alias)
			continue
		}
		st, err := bd.Estado(ctx, tid)
		if err != nil {
			return Verificacion{}, fmt.Errorf("%s: %w", nombre, err)
		}
		if !st.Existe {
			v.mal(ChequeoConteos, "%s (tenant %s): no está en la BD", nombre, tid)
			continue
		}
		v2Emp++

		// RUC y ubigeo.
		if peru.ValidarRUC(st.RUC) != nil || !st.UbigeoExiste {
			v.mal(ChequeoEmpresas, "%s: RUC %s, ubigeo %s (existe: %v)", nombre, st.RUC, st.Ubigeo, st.UbigeoExiste)
		} else {
			v.bien(ChequeoEmpresas, "%s: RUC %s y ubigeo %s", nombre, st.RUC, st.Ubigeo)
		}

		// Establecimientos.
		for _, ep := range e.Establecimientos {
			ok, hay := st.Establecimientos[ep.LegacyID]
			switch {
			case !hay:
				v.mal(ChequeoConteos, "%s: almacén %d no está en la BD", nombre, ep.LegacyID)
			case !ok:
				v.mal(ChequeoUbigeoEst, "%s: almacén %d con ubigeo inexistente", nombre, ep.LegacyID)
			}
		}
		v2Est += len(st.Establecimientos)

		// Usuarios: en la BD y en el IdP con los mismos roles y estado.
		roles, err := rolesEnOrganizacion(ctx, idp, org.ID)
		if err != nil {
			return Verificacion{}, err
		}
		porSub := map[string]UsuarioV2{}
		for _, u := range st.Usuarios {
			porSub[u.ID] = u
			if u.LegacyID != nil {
				v2Usr++
			}
		}
		for _, u := range e.Usuarios {
			ku, err := idp.BuscarUsuarioPorAtributo(ctx, identidad.AttrLegacyUser, strconv.FormatInt(u.LegacyUserID, 10))
			if err != nil {
				return Verificacion{}, err
			}
			if ku == nil {
				v.mal(ChequeoUsuariosIdP, "%s: usuario %d no está en el IdP", nombre, u.LegacyID)
				continue
			}
			fila, ok := porSub[ku.ID]
			if !ok {
				v.mal(ChequeoConteos, "%s: usuario %d (%s) no está en usuarios_empresa", nombre, u.LegacyID, ku.ID)
				continue
			}
			enIdP := roles[ku.ID]
			estadoIdP := EstadoInactivo
			if ku.Enabled {
				estadoIdP = EstadoActivo
			}
			if !slices.Equal(enIdP, fila.Roles) || estadoIdP != fila.Estado {
				v.mal(ChequeoUsuariosIdP, "%s: usuario %d: BD %v/%s, IdP %v/%s", nombre, u.LegacyID, fila.Roles, fila.Estado, enIdP, estadoIdP)
			} else {
				v.bien(ChequeoUsuariosIdP, "%s: usuario %d %v %s", nombre, u.LegacyID, fila.Roles, fila.Estado)
			}
		}

		// IGV.
		if st.IGVPredeterminadas != 1 {
			v.mal(ChequeoIGV, "%s: %d tasas IGV predeterminadas vigentes hoy", nombre, st.IGVPredeterminadas)
		} else {
			v.bien(ChequeoIGV, "%s: 1", nombre)
		}

		// Snapshot.
		if st.Snapshots == 0 {
			v.mal(ChequeoSnapshots, "%s: sin OrganizacionSnapshot posterior al último cambio", nombre)
		} else {
			v.bien(ChequeoSnapshots, "%s: %d encolados (%d sin publicar por el relay)", nombre, st.Snapshots, st.SinPublicar)
		}
	}
	f := v.bien
	if v2Emp != len(p.Empresas) || v2Est != planEst || v2Usr != planUsr {
		f = v.mal
	}
	f(ChequeoConteos, "v2: empresas %d/%d, establecimientos con legacy_id %d/%d, usuarios con legacy_id %d/%d",
		v2Emp, len(p.Empresas), v2Est, planEst, v2Usr, planUsr)

	out := Verificacion{OK: true}
	for _, n := range v.orden {
		c := *v.por[n]
		out.OK = out.OK && c.OK
		out.Chequeos = append(out.Chequeos, c)
	}
	return out, nil
}
