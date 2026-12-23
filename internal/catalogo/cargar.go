package catalogo

import (
	"context"
	"errors"
	"fmt"
	"strconv"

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

// Snapshots pide un CatalogoSnapshot por tenant al servicio (gRPC
// SolicitarSnapshots con svc-migracion, como R242).
type Snapshots interface {
	Solicitar(ctx context.Context, tenants []string) (int, error)
}

// Fallo de un elemento (la carga sigue con el resto).
type Fallo struct {
	Que    string `json:"que"`
	Motivo string `json:"motivo"`
}

// MapaID: fila legada → id v2 en un tenant.
type MapaID struct {
	LegacyID int64  `json:"legacy_id"`
	TenantID string `json:"tenant_id"`
	ID       string `json:"id"`
}

// MapaUnidadVenta: fila de detalle_unidad_productos → unidad de venta. Las
// filas por almacén (legacy_almacen_id ≠ 0) apuntan a la general.
type MapaUnidadVenta struct {
	LegacyID         int64  `json:"legacy_detalle_id"`
	LegacyAlmacenID  int64  `json:"legacy_almacen_id"`
	LegacyProductoID int64  `json:"legacy_producto_id"`
	TenantID         string `json:"tenant_id"`
	ProductoID       string `json:"producto_id"`
	ProductoUnidadID string `json:"producto_unidad_id"`
}

// Mapa legacy → v2 para los módulos siguientes (06, 07…); también queda en
// las columnas legacy_id, salvo las filas por almacén.
type Mapa struct {
	Categorias        []MapaID          `json:"categorias"`
	Marcas            []MapaID          `json:"marcas"`
	Presentaciones    []MapaID          `json:"presentaciones"`
	UnidadesMedida    []MapaID          `json:"unidades_medida"`
	Productos         []MapaID          `json:"productos"`
	ProductoUnidades  []MapaUnidadVenta `json:"producto_unidades"`
	TenantsPorEmpresa map[int64]string  `json:"tenants_por_empresa"`
}

// Resultado de la carga.
type Resultado struct {
	BD                 Cambios  `json:"bd"`
	SnapshotsEncolados int      `json:"snapshots_encolados"` // páginas
	Avisos             []string `json:"avisos"`
	Fallos             []Fallo  `json:"fallos"`
	Mapa               Mapa     `json:"-"`
}

// ErrBloqueado: el mapeo de unidades no permite cargar.
var ErrBloqueado = errors.New("mapeos/unidades-sunat.csv no está listo: no se cargó nada (ver BLOQUEOS)")

// Cargar aplica el plan: una transacción por tenant y, al final, un snapshot
// por tenant cargado. Con bloqueos no escribe nada. Un error de una empresa
// va a Fallos y la carga sigue; los de contexto la cortan.
func Cargar(ctx context.Context, idp IdP, bd Escritor, snaps Snapshots, p Plan) (Resultado, error) {
	res := Resultado{Avisos: []string{}, Fallos: []Fallo{}, Mapa: Mapa{Categorias: []MapaID{}, Marcas: []MapaID{},
		Presentaciones: []MapaID{}, UnidadesMedida: []MapaID{}, Productos: []MapaID{}, ProductoUnidades: []MapaUnidadVenta{},
		TenantsPorEmpresa: map[int64]string{}}}
	if len(p.Bloqueos) > 0 {
		return res, ErrBloqueado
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
		tid, err := tenantDe(ctx, idp, e.LegacyID)
		var c CargaEmpresa
		if err == nil {
			c, err = bd.CargarEmpresa(ctx, tid, e)
		}
		if err != nil {
			if err := fallo(que, err); err != nil {
				return res, err
			}
			continue
		}
		if c.SinReplicaDeOrg {
			res.Avisos = append(res.Avisos, que+": Catálogo no tiene la réplica de Organización de este tenant; ejecute `task organizacion`")
		}
		res.BD.sumar(c.Cambios)
		res.Mapa.agregar(tid.String(), e, c)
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

func (m *Mapa) agregar(tid string, e EmpresaPlan, c CargaEmpresa) {
	m.TenantsPorEmpresa[e.LegacyID] = tid
	for _, x := range []struct {
		dest *[]MapaID
		ids  map[int64]uuid.UUID
	}{
		{&m.Categorias, c.Categorias}, {&m.Marcas, c.Marcas}, {&m.Presentaciones, c.Presentaciones},
		{&m.UnidadesMedida, c.Unidades}, {&m.Productos, c.Productos},
	} {
		for _, l := range claves(x.ids) {
			*x.dest = append(*x.dest, MapaID{LegacyID: l, TenantID: tid, ID: x.ids[l].String()})
		}
	}
	porGeneral := map[int64]MapaUnidadVenta{}
	for _, p := range e.Productos {
		for _, u := range p.Unidades {
			x := MapaUnidadVenta{LegacyID: u.LegacyID, LegacyProductoID: p.LegacyID, TenantID: tid,
				ProductoID: c.Productos[p.LegacyID].String(), ProductoUnidadID: c.UnidadesVenta[u.LegacyID].String()}
			porGeneral[u.LegacyID] = x
			m.ProductoUnidades = append(m.ProductoUnidades, x)
		}
	}
	for _, d := range e.DetallesAlmacen {
		x := porGeneral[d.GeneralID]
		x.LegacyID, x.LegacyAlmacenID = d.LegacyID, d.AlmacenID
		m.ProductoUnidades = append(m.ProductoUnidades, x)
	}
}
