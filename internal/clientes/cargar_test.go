package clientes

import (
	"bytes"
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sygns13/sisventas-v2-migracion-datos/internal/kcadmin"
)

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
}

func (b *bdFalsa) CargarEmpresa(_ context.Context, _ uuid.UUID, e EmpresaPlan) (CargaEmpresa, error) {
	b.cargas++
	c := CargaEmpresa{Clientes: map[int64]uuid.UUID{}, Varios: uuid.New()}
	if e.VariosLegacyID != nil {
		c.Clientes[*e.VariosLegacyID] = c.Varios
	}
	for _, x := range e.Clientes {
		c.Clientes[x.LegacyID] = uuid.New()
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
	return Plan{Empresas: []EmpresaPlan{{LegacyID: 1, VariosLegacyID: new(int64(33)), Clientes: []ClientePlan{{LegacyID: 40}, {LegacyID: 8}}}}}
}

func TestCargar(t *testing.T) {
	sn := &snapsFalso{}
	r, err := Cargar(t.Context(), idpFalso{"1": tenantPrueba}, &bdFalsa{}, sn, planCarga())
	if err != nil || len(r.Fallos) != 0 || r.SnapshotsEncolados != 1 || !slices.Equal(sn.tenants, []string{tenantPrueba}) {
		t.Fatalf("%v %+v %v", err, r, sn.tenants)
	}
	m := r.Mapa
	if len(m.Clientes) != 3 || m.Clientes[0].LegacyID != 8 || m.Clientes[1].LegacyID != 33 || m.Clientes[1].ID != m.ClientesVarios[1] ||
		m.TenantsPorEmpresa[1] != tenantPrueba {
		t.Errorf("mapa = %+v", m)
	}
	var out bytes.Buffer
	if err := EscribirResultado(&out, r); err != nil || !strings.Contains(out.String(), "Sin cambios") {
		t.Errorf("resultado: %v %s", err, out.String())
	}
}

// Una empresa bloqueada no se escribe ni pide snapshot; las demás sí.
func TestCargar_Bloqueada(t *testing.T) {
	p := planCarga()
	p.Empresas[0].Bloqueos = []string{"los clientes 1 y 2 tienen el mismo documento"}
	bd, sn := &bdFalsa{}, &snapsFalso{}
	r, err := Cargar(t.Context(), idpFalso{"1": tenantPrueba}, bd, sn, p)
	if err != nil || len(r.Fallos) != 1 || bd.cargas != 0 || sn.tenants != nil {
		t.Fatalf("%v %+v cargas=%d %v", err, r.Fallos, bd.cargas, sn.tenants)
	}
	p.Empresas = append(p.Empresas, EmpresaPlan{LegacyID: 3})
	if r, err = Cargar(t.Context(), idpFalso{"3": tenantPrueba}, bd, sn, p); err != nil || len(r.Fallos) != 1 || bd.cargas != 1 || len(sn.tenants) != 1 {
		t.Fatalf("%v %+v cargas=%d %v", err, r.Fallos, bd.cargas, sn.tenants)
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
func TestVerificar(t *testing.T) {
	p := Planificar(base(cli(1, tDNI, "48951254", "Ana"), cli(8, tRUC, "65852545332", "RUC malo")), catPrueba)
	p.Empresas = p.Empresas[:1]
	idp := idpFalso{"1": tenantPrueba}
	filas := []fila{
		{varios: true, datos: datosCliente{Tipo: VariosTipo, Numero: VariosNumero, Nombre: VariosNombre, Activo: true}},
		{legacyID: new(int64(1)), datos: p.Empresas[0].Clientes[0].datos()},
		{legacyID: new(int64(8)), datos: p.Empresas[0].Clientes[1].datos()},
	}
	v, err := Verificar(t.Context(), idp, lectorFalso{filas: filas, Snapshots: 1}, p)
	if err != nil || !v.OK {
		t.Fatalf("debe dar verde: %v %+v", err, v)
	}

	rojo := func(nombre string, st EstadoTenant, p Plan, chequeos ...string) {
		t.Helper()
		v, err := Verificar(t.Context(), idp, lectorFalso(st), p)
		if err != nil || v.OK {
			t.Fatalf("%s: %v ok=%v", nombre, err, v.OK)
		}
		for _, c := range v.Chequeos {
			if c.OK == slices.Contains(chequeos, c.Nombre) {
				t.Errorf("%s: %s = %v %v", nombre, c.Nombre, c.OK, c.Detalle)
			}
		}
	}
	rojo("vacía", EstadoTenant{}, p, ChequeoConteos, ChequeoContenido, ChequeoVarios, ChequeoSnapshots)
	malas := append(slices.Clone(filas), fila{sinCola: true, datos: filas[2].datos})
	malas[3].datos.Activo = true
	rojo("RUC inválido activo, repetido y sin cola", EstadoTenant{filas: malas, Snapshots: 1}, p, ChequeoDuplicados, ChequeoFormato, ChequeoCondicion)
	pv := p
	pv.Empresas = slices.Clone(p.Empresas)
	pv.Empresas[0].VariosLegacyID = new(int64(33))
	pv.Excluidos, pv.Conteo.Leidas, pv.Conteo.Excluidas = []Excluido{{LegacyID: 50}}, 3, 1
	rojo("varios sin enlazar y exclusión sin motivo", EstadoTenant{filas: filas, Snapshots: 1}, pv, ChequeoVarios, ChequeoExclusiones)
	pb := p
	pb.Empresas = slices.Clone(p.Empresas)
	pb.Empresas[0].Bloqueos = []string{"x"}
	rojo("bloqueada", EstadoTenant{filas: filas, Snapshots: 1}, pb, ChequeoContenido)

	var out bytes.Buffer
	if err := EscribirVerificacion(&out, v); err != nil || !strings.Contains(out.String(), "VERDE") {
		t.Errorf("%v %s", err, out.String())
	}
	if _, err := Verificar(t.Context(), idpFalso{}, lectorFalso{}, p); err == nil {
		t.Error("sin organización en el IdP debe fallar")
	}
}
