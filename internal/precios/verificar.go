package precios

import (
	"context"
	"fmt"
	"math/big"
	"slices"
	"strconv"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/sygns13/sisventas-v2-libs-go/datos"
	"github.com/sygns13/sisventas-v2-libs-go/tenant"

	pb "github.com/sygns13/sisventas-v2-migracion-datos/internal/snapshots/pb/sv/precios/v1"
)

// Lector: lectura de un tenant de la BD destino (Destino.Estado).
type Lector interface {
	Estado(ctx context.Context, tid uuid.UUID) (EstadoTenant, error)
}

// Motor: el de la v2 (gRPC Cotizar). El error es el status, sin envolver.
type Motor interface {
	Cotizar(ctx context.Context, r *pb.CotizarRequest) (*pb.CotizarResponse, error)
}

type itemActual struct {
	Lista, Unidad, Producto uuid.UUID
	Valor                   string // canónico; "" = quitado
}

// EstadoTenant: lo que la verificación lee de un tenant.
type EstadoTenant struct {
	listas      []lista // todas, también las creadas en la v2
	items       []itemActual
	Snapshots   int // páginas de PreciosSnapshot desde la última escritura de la carga
	SinPublicar int // de esas, sin publicar todavía (relay)
}

// Estado lee el tenant con RLS (solo SELECT).
func (d *Destino) Estado(ctx context.Context, tid uuid.UUID) (EstadoTenant, error) {
	var st EstadoTenant
	err := datos.InTenantTx(tenant.With(ctx, tid), d.Pool, func(tx pgx.Tx) error {
		st = EstadoTenant{}
		var err error
		if st.listas, err = leerListas(ctx, tx, false); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, `SELECT lista_id, producto_unidad_id, producto_id, coalesce(trim_scale(valor)::text, '') FROM items_lista`)
		if err != nil {
			return err
		}
		if st.items, err = pgx.CollectRows(rows, pgx.RowToStructByPos[itemActual]); err != nil {
			return err
		}
		// Los cambios del servicio publican su propio evento: solo cuentan los de la carga.
		return tx.QueryRow(ctx, `SELECT count(*), count(*) FILTER (WHERE publicado_en IS NULL) FROM outbox
WHERE tipo = $1 AND creado_en >= coalesce(GREATEST(
    (SELECT max(actualizado_en) FROM listas_precios WHERE actualizado_por = $2),
    (SELECT max(actualizado_en) FROM items_lista WHERE actualizado_por = $2)), '-infinity')`,
			TipoSnapshot, ActorMigracion).Scan(&st.Snapshots, &st.SinPublicar)
	})
	return st, err
}

// Nombres de los chequeos (design §8, "Verificación").
const (
	ChequeoMapeo       = "mapeo de unidades SUNAT revisado y al día"
	ChequeoConteos     = "conteos (legado = migradas + excluidas; v2 = migradas)"
	ChequeoExclusiones = "exclusiones con motivo"
	ChequeoContenido   = "cada lista y precio de la v2 igual al legado transformado"
	ChequeoBase        = "cada producto activo con precio en \"General\" para su unidad base"
	ChequeoItems       = "Cotizar 1 unidad de cada precio migrado da ese precio"
	ChequeoVentas      = "Cotizar reproduce las ventas de muestra (total, base, IGV e ISC; tolerancia 0.00)"
	ChequeoDerivados   = "precios derivados por factor que cambian en decimal (R262; informativo)"
	ChequeoSnapshots   = "PreciosSnapshot por tenant (posterior a la última carga)"
)

// lineasPorCotizacion: el contrato admite hasta 1000.
const lineasPorCotizacion = 500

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

func (v *Verificacion) anotar(nombre string, ok bool, format string, args ...any) {
	i := slices.IndexFunc(v.Chequeos, func(c Chequeo) bool { return c.Nombre == nombre })
	c := &v.Chequeos[i]
	c.OK = c.OK && ok
	c.Detalle = append(c.Detalle, fmt.Sprintf(format, args...))
	v.OK = v.OK && ok
}

// Verificar compara el plan con la BD destino y con el motor (solo lecturas).
// Un error de E/S corta la verificación (no se da por buena).
func Verificar(ctx context.Context, idp IdP, origen Mapeador, bd Lector, motor Motor, p Plan) (Verificacion, error) {
	v := Verificacion{OK: true}
	for _, n := range []string{ChequeoMapeo, ChequeoConteos, ChequeoExclusiones, ChequeoContenido, ChequeoBase, ChequeoItems,
		ChequeoVentas, ChequeoDerivados, ChequeoSnapshots} {
		v.Chequeos = append(v.Chequeos, Chequeo{Nombre: n, OK: true, Detalle: []string{}})
	}
	for _, b := range p.Bloqueos {
		v.anotar(ChequeoMapeo, false, "%s", b)
	}
	c := p.Conteo
	v.anotar(ChequeoConteos, c.Leidas == c.Migradas+c.Excluidas, "detalle_unidad_productos: legado %d = %d migradas + %d excluidas",
		c.Leidas, c.Migradas, c.Excluidas)
	for _, x := range p.Excluidos {
		if x.Motivo == "" {
			v.anotar(ChequeoExclusiones, false, "detalle %d sin motivo", x.LegacyID)
		}
	}
	v.anotar(ChequeoExclusiones, len(p.Excluidos) == c.Excluidas, "%d filas excluidas, %d listadas", c.Excluidas, len(p.Excluidos))

	enV2 := 0
	for _, e := range p.Empresas {
		nombre := fmt.Sprintf("empresa %d", e.LegacyID)
		tid, ids, err := ubicar(ctx, idp, origen, e.LegacyID)
		if err != nil {
			return Verificacion{}, fmt.Errorf("%s: %w", nombre, err)
		}
		st, err := bd.Estado(ctx, tid)
		if err != nil {
			return Verificacion{}, fmt.Errorf("%s: %w", nombre, err)
		}
		x := verificador{v: &v, motor: motor, nombre: nombre, tid: tid, e: e, ids: ids, st: st}
		enV2 += x.contenido()
		x.base()
		if err := x.items(ctx); err != nil {
			return Verificacion{}, fmt.Errorf("%s: cotizar los precios: %w", nombre, err)
		}
		if err := x.ventas(ctx); err != nil {
			return Verificacion{}, fmt.Errorf("%s: cotizar las ventas: %w", nombre, err)
		}
		x.derivados()
		v.anotar(ChequeoSnapshots, st.Snapshots > 0, "%s: %d páginas encoladas (%d sin publicar por el relay)", nombre, st.Snapshots, st.SinPublicar)
	}
	v.anotar(ChequeoConteos, enV2 == c.Migradas, "v2, precios del plan: %d de %d", enV2, c.Migradas)
	return v, nil
}

// verificador de un tenant.
type verificador struct {
	v      *Verificacion
	motor  Motor
	nombre string
	tid    uuid.UUID
	e      EmpresaPlan
	ids    IDs
	st     EstadoTenant
}

func (x *verificador) valores(ref string) map[uuid.UUID]itemActual {
	out := map[uuid.UUID]itemActual{}
	if l := buscar(x.st.listas, ref); l != nil {
		for _, it := range x.st.items {
			if it.Lista == l.id && it.Valor != "" {
				out[it.Unidad] = it
			}
		}
	}
	return out
}

// contenido compara listas e ítems con el plan y devuelve cuántos ítems del
// plan están en la v2.
func (x *verificador) contenido() int {
	n, difs := 0, 0
	dif := func(format string, args ...any) {
		difs++
		x.v.anotar(ChequeoContenido, false, "%s: %s", x.nombre, fmt.Sprintf(format, args...))
	}
	for _, l := range x.e.Listas {
		quiere := l.cabecera(x.ids)
		h := buscar(x.st.listas, l.Ref)
		if h == nil {
			dif("falta la lista %q", l.Nombre)
			continue
		}
		if x.e.OrigenFecha == origenCorrida {
			quiere.Desde = h.cab.Desde
		}
		if h.cab != quiere {
			dif("lista %q en la BD %+v, se esperaba %+v", l.Nombre, h.cab, quiere)
		}
		hay := x.valores(l.Ref)
		for _, it := range l.Items {
			u := x.ids.Unidades[it.UnidadID]
			a, ok := hay[u.ID]
			if ok {
				n++
			}
			if a.Valor != it.Valor || a.Producto != u.ProductoID {
				dif("%s, detalle %d: precio %q en la BD, se esperaba %s", l.Nombre, it.DetalleID, a.Valor, it.Valor)
			}
		}
	}
	if difs == 0 {
		x.v.anotar(ChequeoContenido, true, "%s: %d listas y %d precios sin diferencias", x.nombre, len(x.e.Listas), n)
	}
	return n
}

func (x *verificador) base() {
	hay := x.valores(RefGeneral)
	faltan := 0
	for _, d := range x.e.BasesActivas {
		if _, ok := hay[x.ids.Unidades[d].ID]; !ok {
			faltan++
			x.v.anotar(ChequeoBase, false, "%s: la unidad base %d no tiene precio", x.nombre, d)
		}
	}
	x.v.anotar(ChequeoBase, faltan == 0, "%s: %d de %d", x.nombre, len(x.e.BasesActivas)-faltan, len(x.e.BasesActivas))
}

// items cotiza una unidad de cada precio migrado, en la fecha en que empieza
// la lista: "General" pedida por id y las demás en su establecimiento, sin
// pedirlas (así se prueba también cuál rige, R455).
func (x *verificador) items(ctx context.Context) error {
	bien, total := 0, 0
	for _, l := range x.e.Listas {
		activos := slices.DeleteFunc(slices.Clone(l.Items), func(it ItemPlan) bool { return !it.Activo })
		total += len(activos)
		h := buscar(x.st.listas, l.Ref)
		if h == nil {
			continue
		}
		r := &pb.CotizarRequest{TenantId: x.tid.String(), Fecha: h.cab.Desde}
		if l.AlmacenID != nil {
			r.EstablecimientoId = x.ids.Establecimientos[*l.AlmacenID].String()
		} else {
			r.ListaId = h.id.String()
			r.EstablecimientoId = x.algunEstablecimiento()
		}
		for grupo := range slices.Chunk(activos, lineasPorCotizacion) {
			r.Lineas = nil
			for _, it := range grupo {
				r.Lineas = append(r.Lineas, x.linea(it.DetalleID, it.UnidadID, "1"))
			}
			res, rechazo, err := x.cotizar(ctx, r)
			if err != nil {
				return err
			}
			if rechazo != "" {
				x.v.anotar(ChequeoItems, false, "%s: %s: %s", x.nombre, l.Nombre, rechazo)
				continue
			}
			for i, it := range grupo {
				a, quiere := res.GetLineas()[i], rat(it.Valor).FloatString(2) // FloatString redondea HALF_UP
				if dio := restar(a.GetTotal(), a.GetIcbper()); dio != quiere || a.GetListaId() != h.id.String() {
					x.v.anotar(ChequeoItems, false, "%s: %s, detalle %d: %s de la lista %s, se esperaba %s", x.nombre, l.Nombre, it.DetalleID,
						dio, a.GetListaId(), quiere)
					continue
				}
				bien++
			}
		}
	}
	x.v.anotar(ChequeoItems, bien == total, "%s: %d de %d", x.nombre, bien, total)
	return nil
}

// ventas vuelve a cotizar la muestra en su fecha y establecimiento, con el
// descuento de cada línea y el rol owner (sin tope). Una diferencia que sale
// de un precio que cambió después de la venta queda explicada; otra, en rojo.
func (x *verificador) ventas(ctx context.Context) error {
	iguales := 0
	for _, m := range x.e.Muestra {
		r := &pb.CotizarRequest{TenantId: x.tid.String(), Fecha: m.Fecha, EstablecimientoId: x.ids.Establecimientos[m.AlmacenID].String(),
			RolesUsuario: []string{"empresa-owner"}}
		var cambiados []string
		for _, l := range m.Lineas {
			pl := x.linea(l.LegacyID, l.UnidadID, l.Cantidad)
			switch {
			case l.Porcentaje != "":
				pl.Descuento = &pb.DescuentoManual{Valor: &pb.DescuentoManual_Porcentaje{Porcentaje: l.Porcentaje}}
			case l.Monto != "":
				pl.Descuento = &pb.DescuentoManual{Valor: &pb.DescuentoManual_Monto{Monto: l.Monto}}
			}
			r.Lineas = append(r.Lineas, pl)
			if l.PrecioVenta != l.PrecioLista {
				cambiados = append(cambiados, fmt.Sprintf("línea %d: se vendió a %s y hoy cuesta %s", l.LegacyID, l.PrecioVenta, l.PrecioLista))
			}
		}
		res, rechazo, err := x.cotizar(ctx, r)
		if err != nil {
			return err
		}
		difs := []string{rechazo}
		if rechazo == "" {
			difs = comparar(m, res)
		}
		switch {
		case len(difs) == 0:
			iguales++
			x.v.anotar(ChequeoVentas, true, "%s: venta %d (%s, %d líneas): %s", x.nombre, m.LegacyID, m.Fecha, len(m.Lineas), m.Total)
		case rechazo == "" && len(cambiados) > 0:
			x.v.anotar(ChequeoVentas, true, "%s: venta %d: difiere porque cambió el precio (%s)", x.nombre, m.LegacyID, strings.Join(cambiados, "; "))
		default:
			x.v.anotar(ChequeoVentas, false, "%s: venta %d: %s", x.nombre, m.LegacyID, strings.Join(difs, "; "))
		}
	}
	x.v.anotar(ChequeoVentas, true, "%s: %d de %d iguales", x.nombre, iguales, len(x.e.Muestra))
	return nil
}

// comparar los importes de una venta con los de la cotización.
func comparar(m VentaMuestra, r *pb.CotizarResponse) []string {
	var difs []string
	t := r.GetTotales()
	base := new(big.Rat).Add(rat(t.GetGravado()), rat(t.GetExonerado()))
	base.Add(base, rat(t.GetInafecto()))
	for _, c := range []struct{ que, legado, v2 string }{
		{"total", m.Total, restar(t.GetTotal(), t.GetIcbper())},
		{"base", m.Base, base.FloatString(2)},
		{"IGV", m.IGV, rat(t.GetIgv()).FloatString(2)},
		{"ISC", m.ISC, rat(t.GetIsc()).FloatString(2)},
	} {
		if c.legado != c.v2 {
			difs = append(difs, fmt.Sprintf("%s: legado %s, v2 %s", c.que, c.legado, c.v2))
		}
	}
	for i, l := range m.Lineas {
		if a := r.GetLineas()[i]; restar(a.GetTotal(), a.GetIcbper()) != l.Total {
			difs = append(difs, fmt.Sprintf("línea %d (producto %d): legado %s, v2 %s", l.LegacyID, l.ProductoID, l.Total,
				restar(a.GetTotal(), a.GetIcbper())))
		}
	}
	return difs
}

func (x *verificador) derivados() {
	enV2 := 0
	for _, d := range x.e.Derivados {
		donde := "el producto no tiene esa unidad en la v2"
		if d.EnV2 {
			donde = "rige en la v2"
			enV2++
		}
		x.v.anotar(ChequeoDerivados, true, "%s: %s, %s (%s × %s): legado %s, v2 %s; %s", x.nombre, d.Producto, d.Unidad, d.PrecioBase, d.Factor,
			d.Legado, d.V2, donde)
	}
	x.v.anotar(ChequeoDerivados, true, "%s: %d de %d combinaciones producto-unidad sin precio propio cambian (%d existen en la v2)", x.nombre, len(x.e.Derivados),
		x.e.Derivables, enV2)
}

func (x *verificador) linea(id, unidad int64, cantidad string) *pb.LineaEntrada {
	u := x.ids.Unidades[unidad]
	return &pb.LineaEntrada{LineaId: strconv.FormatInt(id, 10), ProductoId: u.ProductoID.String(), ProductoUnidadId: u.ID.String(), Cantidad: cantidad}
}

// algunEstablecimiento: el de menor id legado. Cotizar exige uno aunque la
// lista pedida valga para todos; sin ninguno, el del tenant (no lo valida).
func (x *verificador) algunEstablecimiento() string {
	id, menor := x.tid, int64(0)
	for l, e := range x.ids.Establecimientos {
		if menor == 0 || l < menor {
			id, menor = e, l
		}
	}
	return id.String()
}

// cotizar separa un rechazo del documento (sus códigos por línea) de un error
// de E/S o de permisos, que corta la verificación.
func (x *verificador) cotizar(ctx context.Context, r *pb.CotizarRequest) (*pb.CotizarResponse, string, error) {
	res, err := x.motor.Cotizar(ctx, r)
	s := status.Convert(err)
	switch s.Code() {
	case codes.OK:
		if len(res.GetLineas()) != len(r.GetLineas()) {
			return nil, "", fmt.Errorf("la cotización trae %d líneas de %d", len(res.GetLineas()), len(r.GetLineas()))
		}
		return res, "", nil
	case codes.FailedPrecondition, codes.NotFound:
		motivos := []string{"rechazada"}
		for _, d := range s.Details() {
			if dr, ok := d.(*pb.DetalleRechazo); ok {
				for _, e := range dr.GetErrores() {
					motivos = append(motivos, "línea "+e.GetLineaId()+" "+e.GetCodigo())
				}
			}
		}
		return nil, strings.Join(motivos, ", "), nil
	}
	return nil, "", err
}

// restar a − b con 2 decimales.
func restar(a, b string) string { return new(big.Rat).Sub(rat(a), rat(b)).FloatString(2) }
