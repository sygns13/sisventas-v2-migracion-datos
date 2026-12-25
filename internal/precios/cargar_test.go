package precios

import (
	"bytes"
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/sygns13/sisventas-v2-migracion-datos/internal/kcadmin"
	"github.com/sygns13/sisventas-v2-migracion-datos/internal/legado"
	pb "github.com/sygns13/sisventas-v2-migracion-datos/internal/snapshots/pb/sv/precios/v1"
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
	p8, p9 := uuid.New(), uuid.New()
	return IDs{Establecimientos: map[int64]uuid.UUID{1: uuid.New(), 2: uuid.New()},
		Unidades: map[int64]Unidad{80: {uuid.New(), p8}, 81: {uuid.New(), p8}, 90: {uuid.New(), p9}}}
}

type bdFalsa struct {
	err    error
	cargas int
}

func (b *bdFalsa) CargarEmpresa(_ context.Context, _ uuid.UUID, e EmpresaPlan, ids IDs) (CargaEmpresa, error) {
	b.cargas++
	c := CargaEmpresa{Listas: map[string]uuid.UUID{}}
	for _, l := range e.Listas {
		c.Listas[l.Ref] = uuid.New()
	}
	return c, errors.Join(ids.comprobar(e), b.err)
}

type snapsFalso struct {
	tenants []string
	err     error
}

func (s *snapsFalso) Solicitar(_ context.Context, ts []string) (int, error) {
	s.tenants = ts
	return len(ts), s.err
}

func planBase() Plan {
	d, cat := base()
	d.Ventas = []legado.Venta{venta(1, 1, linea(1, 8, "Unidad", 1, 5.5))}
	return Planificar(d, cat, hoy)
}

func TestCargar(t *testing.T) {
	sn := &snapsFalso{}
	r, err := Cargar(t.Context(), idpFalso{"1": tenantPrueba}, origenFalso{idsDe()}, &bdFalsa{}, sn, planBase())
	if err != nil || len(r.Fallos) != 0 || r.SnapshotsEncolados != 1 || !slices.Equal(sn.tenants, []string{tenantPrueba}) {
		t.Fatalf("%v %+v %v", err, r, sn.tenants)
	}
	m := r.Mapa
	if len(m.Listas) != 2 || m.Listas[0].AlmacenID != nil || *m.Listas[1].AlmacenID != 1 || m.TenantsPorEmpresa[1] != tenantPrueba {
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
}

func TestCargar_Fallos(t *testing.T) {
	sinAlmacen := idsDe()
	delete(sinAlmacen.Establecimientos, 1)
	sinUnidad := idsDe()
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

func TestConflictos(t *testing.T) {
	e, ids := planBase().Empresas[0], idsDe()
	general := lista{id: uuid.New(), ref: RefGeneral, cab: e.Listas[0].cabecera(ids)}
	otra := func(cambia func(*cabecera)) lista {
		c := cabecera{Nombre: "Mayorista", IncluyeImpuesto: true, Desde: "2020-01-01", Activo: true}
		cambia(&c)
		return lista{id: uuid.New(), cab: c}
	}
	est := ids.Establecimientos[1].String()
	sinIGV := general
	sinIGV.cab.IncluyeImpuesto = false
	for nombre, c := range map[string]struct {
		hay    []lista
		quiere string
	}{
		"nada":                      {nil, ""},
		"la migrada y otra":         {[]lista{general, otra(func(*cabecera) {})}, ""},
		"otra predeterminada":       {[]lista{otra(func(c *cabecera) { c.Predeterminada = true })}, "predeterminada"},
		"mismo nombre":              {[]lista{otra(func(c *cabecera) { c.Nombre = "GENERAL" })}, "otra lista llamada"},
		"mismo establecimiento":     {[]lista{otra(func(c *cabecera) { c.Establecimientos = est })}, "otra lista activa"},
		"establecimiento, inactiva": {[]lista{otra(func(c *cabecera) { c.Establecimientos, c.Activo = est, false })}, ""},
		"establecimiento, terminó":  {[]lista{otra(func(c *cabecera) { c.Establecimientos, c.Hasta = est, "2023-09-07" })}, ""},
		"establecimiento, coincide": {[]lista{otra(func(c *cabecera) { c.Establecimientos, c.Hasta = est, "2023-09-08" })}, "otra lista activa"},
		"migrada sin IGV":           {[]lista{sinIGV}, "ya no incluye el IGV"},
	} {
		err := conflictos(c.hay, e, ids)
		if (err == nil) != (c.quiere == "") || err != nil && !strings.Contains(err.Error(), c.quiere) {
			t.Errorf("%s: %v", nombre, err)
		}
	}
}

type lectorFalso struct{ st *EstadoTenant }

func (l lectorFalso) Estado(context.Context, uuid.UUID) (EstadoTenant, error) { return *l.st, nil }

// motorFalso responde lo mismo que el plan, salvo lo que altere la prueba.
type motorFalso struct {
	precios map[string]string // producto_unidad_id → precio en la lista pedida o en el almacén
	listaDe map[string]string // establecimiento_id → lista que rige
	totales *pb.Totales       // de la venta
	altera  func(*pb.CotizarResponse)
	err     error
	pedidos []*pb.CotizarRequest
}

func (m *motorFalso) Cotizar(_ context.Context, r *pb.CotizarRequest) (*pb.CotizarResponse, error) {
	m.pedidos = append(m.pedidos, r)
	if m.err != nil {
		return nil, m.err
	}
	res := &pb.CotizarResponse{Totales: m.totales}
	for _, l := range r.GetLineas() {
		lista := r.GetListaId()
		if lista == "" {
			lista = m.listaDe[r.GetEstablecimientoId()]
		}
		total := m.precios[lista+l.GetProductoUnidadId()]
		if l.GetCantidad() == "2" {
			total = "11.50" // 2 × 5.50 + ICBPER
		}
		icbper := "0"
		if l.GetCantidad() == "2" {
			icbper = "0.50"
		}
		res.Lineas = append(res.Lineas, &pb.LineaCalculada{LineaId: l.GetLineaId(), Total: total, Icbper: icbper, ListaId: lista})
	}
	if m.altera != nil {
		m.altera(res)
	}
	return res, nil
}

func chequeo(v Verificacion, nombre string) Chequeo {
	return v.Chequeos[slices.IndexFunc(v.Chequeos, func(c Chequeo) bool { return c.Nombre == nombre })]
}

func TestVerificar(t *testing.T) {
	p, ids, idp := planBase(), idsDe(), idpFalso{"1": tenantPrueba}
	e := p.Empresas[0]
	bueno := func() (EstadoTenant, *motorFalso) {
		st := EstadoTenant{Snapshots: 1}
		m := &motorFalso{precios: map[string]string{}, listaDe: map[string]string{},
			totales: &pb.Totales{Gravado: "10.00", Exonerado: "0.00", Inafecto: "0.00", Igv: "1.80", Isc: "0.00", Icbper: "0.50", Total: "12.30"}}
		for _, l := range e.Listas {
			h := lista{id: uuid.New(), ref: l.Ref, cab: l.cabecera(ids)}
			st.listas = append(st.listas, h)
			m.listaDe[h.cab.Establecimientos] = h.id.String()
			for _, it := range l.Items {
				u := ids.Unidades[it.UnidadID]
				st.items = append(st.items, itemActual{h.id, u.ID, u.ProductoID, it.Valor})
				m.precios[h.id.String()+u.ID.String()] = it.Valor
			}
		}
		return st, m
	}
	verificar := func(st EstadoTenant, m *motorFalso, p Plan) (Verificacion, error) {
		return Verificar(t.Context(), idp, origenFalso{ids}, lectorFalso{&st}, m, p)
	}
	st, m := bueno()
	v, err := verificar(st, m, p)
	if err != nil || !v.OK {
		t.Fatalf("debe dar verde: %v %+v", err, v)
	}
	// La venta va en su fecha y local, con rol owner; los ítems, en la fecha de la lista.
	if ult := m.pedidos[len(m.pedidos)-1]; ult.GetFecha() != "2025-01-02" || ult.GetEstablecimientoId() != ids.Establecimientos[1].String() ||
		!slices.Equal(ult.GetRolesUsuario(), []string{"empresa-owner"}) || ult.GetListaId() != "" {
		t.Errorf("venta pedida = %v", ult)
	}
	if m.pedidos[0].GetFecha() != "2023-09-08" || m.pedidos[0].GetListaId() == "" || m.pedidos[1].GetListaId() != "" {
		t.Errorf("ítems pedidos = %v", m.pedidos[:2])
	}
	var out bytes.Buffer
	if err := EscribirVerificacion(&out, v); err != nil || !strings.Contains(out.String(), "VERDE") {
		t.Errorf("%v %s", err, out.String())
	}

	rechazo, err := status.New(codes.FailedPrecondition, "x").WithDetails(&pb.DetalleRechazo{Errores: []*pb.ErrorLinea{{LineaId: "82", Codigo: "PRECIO_NO_DEFINIDO"}}})
	if err != nil {
		t.Fatal(err)
	}
	for nombre, c := range map[string]struct {
		cambia   func(*EstadoTenant, *motorFalso, *Plan)
		chequeos []string
		detalle  string
	}{
		"BD vacía": {func(s *EstadoTenant, m *motorFalso, _ *Plan) { *s, m.err = EstadoTenant{}, rechazo.Err() },
			[]string{ChequeoConteos, ChequeoContenido, ChequeoBase, ChequeoItems, ChequeoVentas, ChequeoSnapshots}, "falta la lista"},
		"precio cambiado": {func(s *EstadoTenant, _ *motorFalso, _ *Plan) { s.items[0].Valor = "9" }, []string{ChequeoContenido}, `"9"`},
		"precio quitado":  {func(s *EstadoTenant, _ *motorFalso, _ *Plan) { s.items[0].Valor = "" }, []string{ChequeoConteos, ChequeoContenido, ChequeoBase}, ""},
		"cabecera":        {func(s *EstadoTenant, _ *motorFalso, _ *Plan) { s.listas[0].cab.DerivarPorFactor = false }, []string{ChequeoContenido}, ""},
		"rige otra lista": {func(_ *EstadoTenant, m *motorFalso, _ *Plan) { m.listaDe = map[string]string{} }, []string{ChequeoItems}, "se esperaba 5.50"},
		"rechazo": {func(_ *EstadoTenant, m *motorFalso, _ *Plan) { m.err = rechazo.Err() }, []string{ChequeoItems, ChequeoVentas},
			"línea 82 PRECIO_NO_DEFINIDO"},
		"un céntimo de IGV": {func(_ *EstadoTenant, m *motorFalso, _ *Plan) { m.totales.Igv = "1.81" }, []string{ChequeoVentas}, "IGV: legado 1.80, v2 1.81"},
		"total de una línea": {func(_ *EstadoTenant, m *motorFalso, _ *Plan) {
			m.altera = func(r *pb.CotizarResponse) {
				if r.GetLineas()[0].GetIcbper() != "0" {
					r.Lineas[0].Total = "11.51"
				}
			}
		}, []string{ChequeoVentas}, "línea 1 (producto 8): legado 11.00, v2 11.01"},
		"exclusión sin motivo y bloqueo": {func(_ *EstadoTenant, _ *motorFalso, p *Plan) {
			p.Excluidos = slices.Clone(p.Excluidos)
			p.Excluidos[0].Motivo = ""
			p.Bloqueos = []string{"x"}
		}, []string{ChequeoMapeo, ChequeoExclusiones}, ""},
	} {
		t.Run(nombre, func(t *testing.T) {
			st, m := bueno()
			px := p
			c.cambia(&st, m, &px)
			v, err := verificar(st, m, px)
			if err != nil || v.OK {
				t.Fatalf("%v ok=%v", err, v.OK)
			}
			var todo []string
			for _, x := range v.Chequeos {
				if x.OK == slices.Contains(c.chequeos, x.Nombre) {
					t.Errorf("%s = %v %v", x.Nombre, x.OK, x.Detalle)
				}
				todo = append(todo, x.Detalle...)
			}
			if !strings.Contains(strings.Join(todo, "\n"), c.detalle) {
				t.Errorf("falta %q en %v", c.detalle, todo)
			}
		})
	}

	t.Run("precio cambiado después de la venta: explicado", func(t *testing.T) {
		st, m := bueno()
		m.totales.Total = "13.00"
		px := p
		px.Empresas = slices.Clone(p.Empresas)
		px.Empresas[0].Muestra = []VentaMuestra{px.Empresas[0].Muestra[0]}
		px.Empresas[0].Muestra[0].Lineas = []LineaMuestra{px.Empresas[0].Muestra[0].Lineas[0]}
		px.Empresas[0].Muestra[0].Lineas[0].PrecioVenta = "5"
		v, err := verificar(st, m, px)
		if err != nil || !v.OK || !strings.Contains(strings.Join(chequeo(v, ChequeoVentas).Detalle, " "), "cambió el precio") {
			t.Errorf("%v %+v", err, chequeo(v, ChequeoVentas))
		}
	})
	t.Run("sin permiso o sin organización: corta", func(t *testing.T) {
		st, m := bueno()
		m.err = status.Error(codes.PermissionDenied, "falta precios:cotizar")
		if _, err := verificar(st, m, p); status.Code(errors.Unwrap(err)) != codes.PermissionDenied {
			t.Errorf("err = %v", err)
		}
		if _, err := Verificar(t.Context(), idpFalso{}, origenFalso{ids}, lectorFalso{&st}, m, p); err == nil {
			t.Error("sin organización en el IdP debe fallar")
		}
	})
}

func TestEscribirVaciado(t *testing.T) {
	ts := []TenantMigrado{{TenantID: uuid.New(), Migradas: 4, Filas: 30}}
	for _, c := range []struct {
		ts        []TenantMigrado
		ejecutado bool
		quiere    string
	}{{nil, false, "No hay tenants"}, {ts, false, "Sin --si"}, {ts, true, "30 filas borradas"}} {
		var out bytes.Buffer
		if err := EscribirVaciado(&out, c.ts, c.ejecutado); err != nil || !strings.Contains(out.String(), c.quiere) {
			t.Errorf("%v %s", err, out.String())
		}
	}
}
