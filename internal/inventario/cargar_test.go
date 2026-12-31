package inventario

import (
	"bytes"
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sygns13/sisventas-v2-migracion-datos/internal/kcadmin"
)

const tenantPrueba = "01938f00-0000-7000-8000-000000000001"

type idpFalso map[string]string // legacy_empresa_id → alias

func (f idpFalso) BuscarOrganizacionPorAtributo(_ context.Context, clave, valor string) (*kcadmin.Organizacion, error) {
	if a, ok := f[valor]; ok && clave == "legacy_empresa_id" {
		return &kcadmin.Organizacion{Alias: a}, nil
	}
	return nil, nil
}

type origenFalso struct{ ids IDs }

func (o origenFalso) IDs(context.Context, uuid.UUID) (IDs, error) { return o.ids, nil }

// idsDe todo lo que usan las pruebas del plan.
func idsDe() IDs {
	return IDs{Establecimientos: map[int64]uuid.UUID{1: uuid.New(), 2: uuid.New()}, Productos: map[int64]uuid.UUID{8: uuid.New(), 9: uuid.New()},
		Unidades: map[int64]uuid.UUID{80: uuid.New(), 81: uuid.New(), 90: uuid.New()}, Usuarios: map[int64]string{2: "sub-2"}}
}

type bdFalsa struct {
	err    error
	cargas int
}

func (b *bdFalsa) CargarEmpresa(_ context.Context, _ uuid.UUID, e EmpresaPlan, ids IDs) (Cambios, error) {
	b.cargas++
	return Cambios{}, errors.Join(ids.comprobar(e), b.err)
}

type snapsFalso struct {
	tenants []string
	err     error
}

func (s *snapsFalso) Solicitar(_ context.Context, ts []string) (int, error) {
	s.tenants = ts
	return len(ts), s.err
}

func planBase() Plan { return Planificar(base()) }

func TestCargar(t *testing.T) {
	sn := &snapsFalso{}
	r, err := Cargar(t.Context(), idpFalso{"1": tenantPrueba}, origenFalso{idsDe()}, &bdFalsa{}, sn, planBase())
	if err != nil || len(r.Fallos) != 0 || r.SnapshotsEncolados != 1 || !slices.Equal(sn.tenants, []string{tenantPrueba}) {
		t.Fatalf("%v %+v %v", err, r, sn.tenants)
	}
	if m := r.Mapa; len(m.Lotes) != 2 || m.Lotes[0].LegacyID != 11 || m.TenantsPorEmpresa[1] != tenantPrueba {
		t.Errorf("mapa = %+v", m)
	}
	var out bytes.Buffer
	if err := EscribirResultado(&out, r); err != nil || !strings.Contains(out.String(), "Sin cambios") {
		t.Errorf("resultado: %v %s", err, out.String())
	}
}

func TestCargar_Bloqueos(t *testing.T) {
	p, bd := planBase(), &bdFalsa{}
	p.Bloqueos = []string{"unidad 4: sin revisado = si"}
	if _, err := Cargar(t.Context(), idpFalso{"1": tenantPrueba}, origenFalso{idsDe()}, bd, &snapsFalso{}, p); err == nil || bd.cargas != 0 {
		t.Fatalf("err=%v cargas=%d", err, bd.cargas)
	}
	d, cat := base()
	d.Stocks[0].Cantidad = new(99.0)
	sn := &snapsFalso{}
	r, err := Cargar(t.Context(), idpFalso{"1": tenantPrueba}, origenFalso{idsDe()}, bd, sn, Planificar(d, cat))
	if err != nil || bd.cargas != 0 || len(r.Fallos) != 1 || !strings.Contains(r.Fallos[0].Motivo, "P-INV-07") || sn.tenants != nil {
		t.Fatalf("empresa bloqueada: %v %+v", err, r)
	}
}

func TestCargar_Fallos(t *testing.T) {
	sinAlmacen, sinProducto, sinUnidad := idsDe(), idsDe(), idsDe()
	delete(sinAlmacen.Establecimientos, 1)
	delete(sinProducto.Productos, 9)
	delete(sinUnidad.Unidades, 81)
	for nombre, c := range map[string]struct {
		idp    idpFalso
		ids    IDs
		bd     bdFalsa
		sn     snapsFalso
		quiere string
	}{
		"sin organización":  {idpFalso{}, idsDe(), bdFalsa{}, snapsFalso{}, "task identidad"},
		"alias sin formato": {idpFalso{"1": "x"}, idsDe(), bdFalsa{}, snapsFalso{}, "UUID"},
		"sin almacén":       {idpFalso{"1": tenantPrueba}, sinAlmacen, bdFalsa{}, snapsFalso{}, "almacén 1 (ejecute"},
		"sin producto":      {idpFalso{"1": tenantPrueba}, sinProducto, bdFalsa{}, snapsFalso{}, "producto 9"},
		"sin unidad":        {idpFalso{"1": tenantPrueba}, sinUnidad, bdFalsa{}, snapsFalso{}, "unidad de venta 81"},
		"BD":                {idpFalso{"1": tenantPrueba}, idsDe(), bdFalsa{err: errors.New("zas")}, snapsFalso{}, "zas"},
		"snapshots":         {idpFalso{"1": tenantPrueba}, idsDe(), bdFalsa{}, snapsFalso{err: errors.New("zas")}, "zas"},
	} {
		r, err := Cargar(t.Context(), c.idp, origenFalso{c.ids}, &c.bd, &c.sn, planBase())
		if err != nil || len(r.Fallos) != 1 || !strings.Contains(r.Fallos[0].Motivo, c.quiere) {
			t.Errorf("%s: %v %+v", nombre, err, r.Fallos)
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := Cargar(ctx, idpFalso{}, origenFalso{}, &bdFalsa{}, &snapsFalso{}, planBase()); !errors.Is(err, context.Canceled) {
		t.Errorf("cancelado: %v", err)
	}
}

func TestFilas(t *testing.T) {
	tid, ids, e := uuid.MustParse(tenantPrueba), idsDe(), planBase().Empresas[0]
	a, b := e.filas(tid, ids), e.filas(tid, ids)
	if d := a.diferencias(b); len(d) != 0 || a.total() != 2+2+4+5+3 {
		t.Fatalf("dos planes iguales difieren: %v (%d filas)", d, a.total())
	}
	if m := a.meses(); !slices.Equal(m, []string{"2022-05-01"}) {
		t.Errorf("meses = %v", m)
	}
	if otro := e.filas(uuid.New(), ids); len(a.diferencias(otro)) == 0 {
		t.Error("los ids deben depender del tenant")
	}
	// Lo que fija la hora de la carga y el autor no cuentan como diferencia.
	b.fechar(time.Date(2026, 1, 1, 3, 0, 0, 0, time.UTC))
	inicial := idDe(tid, "documento:inicial:1")
	if d := b.documentos[inicial]; d.CreadoEn.IsZero() || d.CreadoPor != ActorMigracion {
		t.Errorf("inicial = %+v", d)
	}
	if m := b.movimientos[idDe(tid, "movimiento:inicial:1:8")]; m.FechaNegocio != "2025-12-31" || !m.RegistradoEn.Equal(b.documentos[inicial].CreadoEn) {
		t.Errorf("movimiento inicial = %+v", m)
	}
	h := b.documentos[idDe(tid, "documento:retiro_entrada_productos:1")]
	if h.CreadoPor != "sub-2" {
		t.Errorf("histórico = %+v", h)
	}
	h.CreadoPor = "otro"
	b.documentos[h.ID] = h
	if d := a.diferencias(b); len(d) != 0 {
		t.Errorf("diferencias = %v", d)
	}
	// Un movimiento de la v2, una existencia que cambió y un lote que falta.
	b.movimientos[uuid.New()] = movimiento{}
	k := claveV2{ids.Productos[8], ids.Establecimientos[1]}
	x := b.existencias[k]
	x.Fisico = "99"
	b.existencias[k] = x
	delete(b.lotes, idDe(tid, "lote:11"))
	if d := strings.Join(a.diferencias(b), "\n"); strings.Count(d, "\n") != 2 || !strings.Contains(d, "creado en la v2") || !strings.Contains(d, "falta lote") ||
		!strings.Contains(d, "se esperaba") {
		t.Errorf("diferencias = %s", d)
	}
}

func TestResumir(t *testing.T) {
	if s := resumir([]string{"a", "b", "c"}, 2); s != "a; b; y 1 más" {
		t.Error(s)
	}
}

type lectorFalso struct{ st *EstadoTenant }

func (l lectorFalso) Estado(context.Context, uuid.UUID) (EstadoTenant, error) { return *l.st, nil }

func TestVerificar(t *testing.T) {
	ids, tid := idsDe(), uuid.MustParse(tenantPrueba)
	p8, e1 := ids.Productos[8], ids.Establecimientos[1]
	for nombre, c := range map[string]struct {
		cambio func(*Plan, *EstadoTenant)
		rojos  []string
	}{
		"verde": {func(*Plan, *EstadoTenant) {}, nil},
		"físico": {func(_ *Plan, st *EstadoTenant) {
			x := st.filas.existencias[claveV2{p8, e1}]
			x.Fisico = "90"
			st.filas.existencias[claveV2{p8, e1}] = x
		}, []string{ChequeoFisico, ChequeoLotes, ChequeoKardex, ChequeoContenido}},
		"negativa": {func(_ *Plan, st *EstadoTenant) {
			k := claveV2{uuid.New(), e1}
			st.filas.existencias[k] = existencia{Producto: k.producto, Establecimiento: e1, Fisico: "-1"}
		}, []string{ChequeoNegativos, ChequeoContenido}},
		"lote": {func(_ *Plan, st *EstadoTenant) { delete(st.filas.lotes, idDe(tid, "lote:11")) }, []string{ChequeoLotes, ChequeoContenido}},
		"kardex": {func(_ *Plan, st *EstadoTenant) { delete(st.filas.movimientos, idDe(tid, "movimiento:1")) },
			[]string{ChequeoKardex, ChequeoContenido}},
		"costo":           {func(_ *Plan, st *EstadoTenant) { delete(st.filas.costos, ids.Unidades[81]) }, []string{ChequeoContenido}},
		"sin snapshot":    {func(_ *Plan, st *EstadoTenant) { st.Snapshots = 0 }, []string{ChequeoSnapshots}},
		"sin activar":     {func(_ *Plan, st *EstadoTenant) { st.Estado = "INICIALIZANDO" }, []string{ChequeoSnapshots}},
		"mapeo":           {func(p *Plan, _ *EstadoTenant) { p.Bloqueos = []string{"x"} }, []string{ChequeoMapeo}},
		"P-INV-07":        {func(p *Plan, _ *EstadoTenant) { p.Empresas[0].Bloqueos = []string{"x"} }, []string{ChequeoBloqueos}},
		"conteo":          {func(p *Plan, _ *EstadoTenant) { p.Conteos[TablaLotes].Leidas++ }, []string{ChequeoConteos}},
		"sin motivo":      {func(p *Plan, _ *EstadoTenant) { p.Excluidos[0].Motivo = "" }, []string{ChequeoExclusiones}},
		"excluida oculta": {func(p *Plan, _ *EstadoTenant) { p.Excluidos = nil }, []string{ChequeoExclusiones}},
	} {
		d, cat := base()
		d.Stocks = append(d.Stocks, stock(4, 9, 2, -3), stock(5, 8, 3, 30)) // negativo y excluido
		p := Planificar(d, cat)
		st := EstadoTenant{filas: p.Empresas[0].filas(tid, ids), Estado: "ACTIVO", Snapshots: 1}
		c.cambio(&p, &st)
		v, err := Verificar(t.Context(), idpFalso{"1": tenantPrueba}, origenFalso{ids}, lectorFalso{&st}, p)
		if err != nil {
			t.Fatalf("%s: %v", nombre, err)
		}
		var rojos []string
		for _, ch := range v.Chequeos {
			if !ch.OK {
				rojos = append(rojos, ch.Nombre)
			}
		}
		if !slices.Equal(rojos, c.rojos) || v.OK != (len(c.rojos) == 0) {
			t.Errorf("%s: en rojo %q, se esperaba %q", nombre, rojos, c.rojos)
		}
		var out bytes.Buffer
		if err := EscribirVerificacion(&out, v); err != nil || strings.Contains(out.String(), "VERDE") != v.OK {
			t.Errorf("%s: %v %s", nombre, err, out.String())
		}
	}
	if _, err := Verificar(t.Context(), idpFalso{}, origenFalso{ids}, lectorFalso{&EstadoTenant{}}, planBase()); err == nil {
		t.Error("sin organización debe cortar")
	}
}

func TestEscribirVaciado(t *testing.T) {
	for _, c := range []struct {
		ts     []TenantMigrado
		si     bool
		quiere string
	}{{nil, true, "No hay tenants"}, {[]TenantMigrado{{Migrados: 3, Filas: 9}}, true, "9 filas borradas"}, {[]TenantMigrado{{}}, false, "Sin --si"}} {
		var out bytes.Buffer
		if err := EscribirVaciado(&out, c.ts, c.si); err != nil || !strings.Contains(out.String(), c.quiere) {
			t.Errorf("%v %s", err, out.String())
		}
	}
}
