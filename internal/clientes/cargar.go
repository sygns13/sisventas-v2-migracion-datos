package clientes

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/google/uuid"

	"github.com/sygns13/sisventas-v2-migracion-datos/internal/identidad"
	"github.com/sygns13/sisventas-v2-migracion-datos/internal/kcadmin"
)

// IdP: solo lectura, para el tenant_id vigente de cada empresa (alias de su
// organización; la crean identidad y organizacion).
type IdP interface {
	BuscarOrganizacionPorAtributo(ctx context.Context, clave, valor string) (*kcadmin.Organizacion, error)
}

// Escritor: la BD destino (Destino).
type Escritor interface {
	CargarEmpresa(ctx context.Context, tid uuid.UUID, e EmpresaPlan) (CargaEmpresa, error)
}

// Snapshots pide un ClientesSnapshot por tenant al servicio (gRPC
// SolicitarSnapshots con svc-migracion, como R242).
type Snapshots interface {
	Solicitar(ctx context.Context, tenants []string) (int, error)
}

// Fallo de un elemento (la carga sigue con el resto).
type Fallo struct {
	Que    string `json:"que"`
	Motivo string `json:"motivo"`
}

// MapaID: cliente legado → id v2 en un tenant.
type MapaID struct {
	LegacyID int64  `json:"legacy_id"`
	TenantID string `json:"tenant_id"`
	ID       string `json:"id"`
}

// Mapa legacy → v2 para los módulos siguientes (09, 10); también queda en la
// columna legacy_id. ClientesVarios (por empresa legada): el cliente de las
// ventas sin cliente_id.
type Mapa struct {
	Clientes          []MapaID         `json:"clientes"`
	ClientesVarios    map[int64]string `json:"clientes_varios_por_empresa"`
	TenantsPorEmpresa map[int64]string `json:"tenants_por_empresa"`
}

// Resultado de la carga.
type Resultado struct {
	BD                 Cambios `json:"bd"`
	SnapshotsEncolados int     `json:"snapshots_encolados"` // páginas
	Fallos             []Fallo `json:"fallos"`
	Mapa               Mapa    `json:"-"`
}

// Cargar aplica el plan: una transacción por tenant y, al final, un snapshot
// por tenant cargado. Una empresa con bloqueos no se carga. Un error de una
// empresa va a Fallos y la carga sigue; los de contexto la cortan.
func Cargar(ctx context.Context, idp IdP, bd Escritor, snaps Snapshots, p Plan) (Resultado, error) {
	res := Resultado{Fallos: []Fallo{}, Mapa: Mapa{Clientes: []MapaID{}, ClientesVarios: map[int64]string{}, TenantsPorEmpresa: map[int64]string{}}}
	fallo := func(que string, err error) error {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		res.Fallos = append(res.Fallos, Fallo{Que: que, Motivo: err.Error()})
		return nil
	}
	var tenants []string
	for _, e := range p.Empresas {
		var (
			tid uuid.UUID
			c   CargaEmpresa
			err error
		)
		if len(e.Bloqueos) > 0 {
			err = errors.New("no se cargó: " + strings.Join(e.Bloqueos, "; "))
		} else if tid, err = tenantDe(ctx, idp, e.LegacyID); err == nil {
			c, err = bd.CargarEmpresa(ctx, tid, e)
		}
		if err != nil {
			if err := fallo(fmt.Sprintf("empresa %d", e.LegacyID), err); err != nil {
				return res, err
			}
			continue
		}
		res.BD.sumar(c.Cambios)
		res.Mapa.agregar(tid.String(), e.LegacyID, c)
		tenants = append(tenants, tid.String())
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

// tenantDe: tenant_id vigente de la empresa (alias de la organización).
func tenantDe(ctx context.Context, idp IdP, empresa int64) (uuid.UUID, error) {
	org, err := idp.BuscarOrganizacionPorAtributo(ctx, identidad.AttrLegacyEmpresa, strconv.FormatInt(empresa, 10))
	if err != nil {
		return uuid.Nil, err
	}
	if org == nil {
		return uuid.Nil, errors.New("sin organización en el IdP: ejecute antes `task identidad` y `task organizacion`")
	}
	tid, err := uuid.Parse(org.Alias)
	if err != nil {
		return uuid.Nil, fmt.Errorf("alias de la organización no es un UUID (tenant_id): %q", org.Alias)
	}
	return tid, nil
}

func (m *Mapa) agregar(tid string, empresa int64, c CargaEmpresa) {
	m.TenantsPorEmpresa[empresa] = tid
	m.ClientesVarios[empresa] = c.Varios.String()
	for l, id := range c.Clientes {
		m.Clientes = append(m.Clientes, MapaID{LegacyID: l, TenantID: tid, ID: id.String()})
	}
	slices.SortFunc(m.Clientes, func(a, b MapaID) int { return cmp.Compare(a.LegacyID, b.LegacyID) })
}
