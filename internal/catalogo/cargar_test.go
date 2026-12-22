package catalogo

import (
	"bytes"
	"context"
	"errors"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sygns13/sisventas-v2-migracion-datos/internal/kcadmin"
)

func itoa(n int64) string { return strconv.FormatInt(n, 10) }

type idpFalso map[string]string // legacy_empresa_id → alias

func (f idpFalso) BuscarOrganizacionPorAtributo(_ context.Context, clave, valor string) (*kcadmin.Organizacion, error) {
	if a, ok := f[valor]; ok && clave == "legacy_empresa_id" {
		return &kcadmin.Organizacion{Alias: a}, nil
	}
	return nil, nil
}

type bdFalsa struct {
	err    error
	cargas int
	sinOrg bool
}

func (b *bdFalsa) CargarEmpresa(_ context.Context, _ uuid.UUID, e EmpresaPlan) (CargaEmpresa, error) {
	b.cargas++
	c := CargaEmpresa{Productos: map[int64]uuid.UUID{}, UnidadesVenta: map[int64]uuid.UUID{}, SinReplicaDeOrg: b.sinOrg}
	for _, p := range e.Productos {
		c.Productos[p.LegacyID] = uuid.New()
		for _, u := range p.Unidades {
			c.UnidadesVenta[u.LegacyID] = uuid.New()
		}
	}
	return c, b.err
}

type snapsFalso struct {
	tenants []string
	err     error
}

func (s *snapsFalso) Solicitar(_ context.Context, ts []string) (int, error) {
	s.tenants = ts
	return len(ts), s.err
}

const tenantPrueba = "01938f00-0000-7000-8000-000000000001"

func planCarga() Plan {
	return Plan{Empresas: []EmpresaPlan{{LegacyID: 1, Productos: []ProductoPlan{{LegacyID: 8,
		Unidades: []UnidadVentaPlan{{LegacyID: 2, UnidadID: 1, Factor: "1", EsBase: true}}}},
		DetallesAlmacen: []DetalleAlmacen{{LegacyID: 9, AlmacenID: 3, GeneralID: 2}}}}}
}

func TestCargar(t *testing.T) {
	bd, sn := &bdFalsa{sinOrg: true}, &snapsFalso{}
	r, err := Cargar(t.Context(), idpFalso{"1": tenantPrueba}, bd, sn, planCarga())
	if err != nil || len(r.Fallos) != 0 || r.SnapshotsEncolados != 1 || !slices.Equal(sn.tenants, []string{tenantPrueba}) {
		t.Fatalf("%v %+v %v", err, r, sn.tenants)
	}
	if len(r.Avisos) != 1 {
		t.Errorf("sin réplica de Organización debe avisar: %v", r.Avisos)
	}
	us := r.Mapa.ProductoUnidades
	if len(us) != 2 || us[1].LegacyID != 9 || us[1].LegacyAlmacenID != 3 || us[1].ProductoUnidadID != us[0].ProductoUnidadID ||
		us[1].LegacyProductoID != 8 || r.Mapa.TenantsPorEmpresa[1] != tenantPrueba {
		t.Errorf("mapa = %+v", r.Mapa)
	}
	var out bytes.Buffer
	if err := EscribirResultado(&out, r); err != nil || !strings.Contains(out.String(), "Sin cambios") {
		t.Errorf("resultado: %v %s", err, out.String())
	}
}

func TestCargar_Bloqueado(t *testing.T) {
	p := planCarga()
	p.Bloqueos = []string{"unidad 1: sin revisado = si"}
	bd, sn := &bdFalsa{}, &snapsFalso{}
	if _, err := Cargar(t.Context(), idpFalso{"1": tenantPrueba}, bd, sn, p); !errors.Is(err, ErrBloqueado) || bd.cargas != 0 || sn.tenants != nil {
		t.Fatalf("err=%v cargas=%d snapshots=%v", err, bd.cargas, sn.tenants)
	}
}

func TestCargar_Fallos(t *testing.T) {
	for nombre, c := range map[string]struct {
		idp idpFalso
		bd  bdFalsa
		sn  snapsFalso
	}{
		"sin organización":  {idpFalso{}, bdFalsa{}, snapsFalso{}},
		"alias sin formato": {idpFalso{"1": "x"}, bdFalsa{}, snapsFalso{}},
		"BD":                {idpFalso{"1": tenantPrueba}, bdFalsa{err: errors.New("x")}, snapsFalso{}},
		"snapshots":         {idpFalso{"1": tenantPrueba}, bdFalsa{}, snapsFalso{err: errors.New("x")}},
	} {
		if r, err := Cargar(t.Context(), c.idp, &c.bd, &c.sn, planCarga()); err != nil || len(r.Fallos) != 1 {
			t.Errorf("%s: %v %+v", nombre, err, r.Fallos)
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := Cargar(ctx, idpFalso{}, &bdFalsa{}, &snapsFalso{}, planCarga()); !errors.Is(err, context.Canceled) {
		t.Errorf("cancelado: %v", err)
	}
}

type lectorFalso EstadoTenant

func (l lectorFalso) Estado(context.Context, uuid.UUID) (EstadoTenant, error) {
	return EstadoTenant(l), nil
}

// Una BD vacía o con problemas nunca da verde.
func TestVerificar_Rojo(t *testing.T) {
	d, m := base()
	p := Planificar(d, m, catPrueba)
	p.Excluidos = append(p.Excluidos, Excluido{Tabla: TablaMarcas, LegacyID: 50})
	v, err := Verificar(t.Context(), idpFalso{"1": tenantPrueba}, lectorFalso{ProductosSinUnaBase: []string{"A"},
		UnidadesSinSunat: []string{"B"}, BarrasRepetidos: []string{"C"}}, p)
	if err != nil || v.OK {
		t.Fatalf("%v %+v", err, v)
	}
	for _, c := range v.Chequeos {
		if c.OK != (c.Nombre == ChequeoMapeo) {
			t.Errorf("%s: %v %v", c.Nombre, c.OK, c.Detalle)
		}
	}
	var out bytes.Buffer
	if err := EscribirVerificacion(&out, v); err != nil || !strings.Contains(out.String(), "ROJO") {
		t.Errorf("%v %s", err, out.String())
	}
	if _, err := Verificar(t.Context(), idpFalso{}, lectorFalso{}, p); err == nil {
		t.Error("sin organización en el IdP debe fallar")
	}
}
