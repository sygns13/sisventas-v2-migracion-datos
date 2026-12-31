package inventario

import (
	"context"
	"errors"
	"fmt"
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

// Mapeador: los ids v2 que necesita la carga (Origen).
type Mapeador interface {
	IDs(ctx context.Context, tid uuid.UUID) (IDs, error)
}

// Escritor: la BD destino (Destino).
type Escritor interface {
	CargarEmpresa(ctx context.Context, tid uuid.UUID, e EmpresaPlan, ids IDs) (Cambios, error)
}

// Snapshots pide un InventarioSnapshot por tenant al servicio (gRPC
// SolicitarSnapshots con svc-migracion, como R242).
type Snapshots interface {
	Solicitar(ctx context.Context, tenants []string) (int, error)
}

// Fallo de un elemento (la carga sigue con el resto).
type Fallo struct {
	Que    string `json:"que"`
	Motivo string `json:"motivo"`
}

// MapaLote: lote migrado → id v2 en un tenant.
type MapaLote struct {
	LegacyID int64  `json:"legacy_id"`
	TenantID string `json:"tenant_id"`
	ID       string `json:"id"`
}

// Mapa legacy → v2; también queda en lotes.legacy_id.
type Mapa struct {
	Lotes             []MapaLote       `json:"lotes"`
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
// por tenant cargado. Con bloqueos del mapeo de unidades no carga nada; con
// los de una empresa (P-INV-07), esa no. Un error de una empresa va a Fallos y
// la carga sigue; los de contexto la cortan.
func Cargar(ctx context.Context, idp IdP, origen Mapeador, bd Escritor, snaps Snapshots, p Plan) (Resultado, error) {
	res := Resultado{Fallos: []Fallo{}, Mapa: Mapa{Lotes: []MapaLote{}, TenantsPorEmpresa: map[int64]string{}}}
	if len(p.Bloqueos) > 0 {
		return res, fmt.Errorf("no se cargó nada: %s", strings.Join(p.Bloqueos, "; "))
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
		var (
			tid uuid.UUID
			ids IDs
			c   Cambios
			err error
		)
		if len(e.Bloqueos) > 0 {
			err = errors.New("no se cargó: " + strings.Join(e.Bloqueos, "; "))
		} else if tid, ids, err = ubicar(ctx, idp, origen, e.LegacyID); err == nil {
			c, err = bd.CargarEmpresa(ctx, tid, e, ids)
		}
		if err != nil {
			if err := fallo(fmt.Sprintf("empresa %d", e.LegacyID), err); err != nil {
				return res, err
			}
			continue
		}
		res.BD.sumar(c)
		res.Mapa.TenantsPorEmpresa[e.LegacyID] = tid.String()
		for _, l := range e.Lotes {
			if l.LegacyID != 0 {
				res.Mapa.Lotes = append(res.Mapa.Lotes, MapaLote{LegacyID: l.LegacyID, TenantID: tid.String(), ID: idLote(tid, l).String()})
			}
		}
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

// ubicar: tenant_id vigente de la empresa (alias de la organización) y sus ids.
func ubicar(ctx context.Context, idp IdP, origen Mapeador, empresa int64) (uuid.UUID, IDs, error) {
	org, err := idp.BuscarOrganizacionPorAtributo(ctx, identidad.AttrLegacyEmpresa, strconv.FormatInt(empresa, 10))
	if err != nil {
		return uuid.Nil, IDs{}, err
	}
	if org == nil {
		return uuid.Nil, IDs{}, errors.New("sin organización en el IdP: ejecute antes `task identidad` y `task organizacion`")
	}
	tid, err := uuid.Parse(org.Alias)
	if err != nil {
		return uuid.Nil, IDs{}, fmt.Errorf("alias de la organización no es un UUID (tenant_id): %q", org.Alias)
	}
	ids, err := origen.IDs(ctx, tid)
	return tid, ids, err
}
