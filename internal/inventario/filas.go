package inventario

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// Filas de la BD destino, comparables ("" y uuid.Nil = NULL; decimales sin
// ceros a la derecha). Las etiquetas json son las columnas del INSERT.
type (
	existencia struct {
		Producto        uuid.UUID `json:"producto_id"`
		Establecimiento uuid.UUID `json:"establecimiento_id"`
		Fisico          string    `json:"fisico"`
		Reservado       string    `json:"-"`
		Costo           string    `json:"costo_promedio"`
	}
	lote struct {
		ID              uuid.UUID `json:"id"`
		Producto        uuid.UUID `json:"producto_id"`
		Establecimiento uuid.UUID `json:"establecimiento_id"`
		Codigo          string    `json:"codigo"`
		Ingreso         string    `json:"fecha_ingreso"`
		Vence           string    `json:"fecha_vencimiento"`
		Fisico          string    `json:"fisico"`
		Reservado       string    `json:"-"`
		Orden           int       `json:"orden"`
		Activo          bool      `json:"activo"`
		LegacyID        int64     `json:"legacy_id"` // 0 = NULL
	}
	documento struct {
		ID              uuid.UUID `json:"id"`
		Tipo            string    `json:"tipo"`
		Establecimiento uuid.UUID `json:"establecimiento_id"`
		MotivoCodigo    string    `json:"motivo_codigo"`
		Motivo          string    `json:"motivo"`
		Origen          string    `json:"-"`
		CreadoPor       string    `json:"creado_por"` // no se compara: el sub cambia si se recrea el usuario
		CreadoEn        time.Time `json:"creado_en"`
	}
	movimiento struct {
		ID              uuid.UUID `json:"id"`
		Documento       uuid.UUID `json:"documento_id"`
		Tipo            string    `json:"tipo"`
		Producto        uuid.UUID `json:"producto_id"`
		Establecimiento uuid.UUID `json:"establecimiento_id"`
		Lote            uuid.UUID `json:"lote_id"`
		Cantidad        string    `json:"cantidad_base"`
		Saldo           string    `json:"saldo_base"`
		Costo           string    `json:"costo_unitario"`
		Promedio        string    `json:"costo_promedio_resultante"`
		FechaNegocio    string    `json:"fecha_negocio"`
		RegistradoEn    time.Time `json:"registrado_en"`
	}
	costo struct {
		Unidad   uuid.UUID `json:"producto_unidad_id"`
		Producto uuid.UUID `json:"producto_id"`
		Costo    string    `json:"costo"`
	}
)

type claveV2 struct{ producto, establecimiento uuid.UUID }

// filas del inventario de un tenant.
type filas struct {
	existencias map[claveV2]existencia
	lotes       map[uuid.UUID]lote
	documentos  map[uuid.UUID]documento
	movimientos map[uuid.UUID]movimiento
	costos      map[uuid.UUID]costo // por unidad de venta
}

func nuevasFilas() filas {
	return filas{map[claveV2]existencia{}, map[uuid.UUID]lote{}, map[uuid.UUID]documento{}, map[uuid.UUID]movimiento{}, map[uuid.UUID]costo{}}
}

func (f filas) total() int {
	return len(f.existencias) + len(f.lotes) + len(f.documentos) + len(f.movimientos) + len(f.costos)
}

const (
	origenLegado = "LEGADO"
	// ActorMigracion: creado_por de INICIAL y de los movimientos de un usuario que no se migró.
	ActorMigracion = "svc-migracion"
)

// Ids deterministas (UUID v5 en el espacio del tenant): la misma fila del
// legado es siempre la misma de la v2.
func idDe(tid uuid.UUID, clave string) uuid.UUID {
	return uuid.NewSHA1(tid, []byte("migracion/inventario/"+clave))
}

func idLote(tid uuid.UUID, l LotePlan) uuid.UUID {
	if l.LegacyID == 0 {
		return idDe(tid, fmt.Sprintf("lote:ajuste:%d:%d", l.ProductoID, l.AlmacenID))
	}
	return idDe(tid, fmt.Sprintf("lote:%d", l.LegacyID))
}

// filas que el plan debe dejar en la v2. Lo que depende de la hora de la carga
// (INICIAL y el ingreso de AJUSTE-MIGRACION) va en cero: lo pone fechar.
func (e EmpresaPlan) filas(tid uuid.UUID, ids IDs) filas {
	f := nuevasFilas()
	for _, x := range e.Existencias {
		k := claveV2{ids.Productos[x.ProductoID], ids.Establecimientos[x.AlmacenID]}
		f.existencias[k] = existencia{Producto: k.producto, Establecimiento: k.establecimiento, Fisico: x.Fisico, Reservado: "0", Costo: x.CostoPromedio}
	}
	lotes := map[int64]uuid.UUID{}
	for _, l := range e.Lotes {
		id := idLote(tid, l)
		if l.LegacyID != 0 {
			lotes[l.LegacyID] = id
		}
		f.lotes[id] = lote{ID: id, Producto: ids.Productos[l.ProductoID], Establecimiento: ids.Establecimientos[l.AlmacenID], Codigo: l.Codigo,
			Ingreso: l.FechaIngreso, Vence: l.FechaVencimiento, Fisico: l.Fisico, Reservado: "0", Orden: l.Orden, Activo: l.Activo, LegacyID: l.LegacyID}
	}
	for _, d := range e.Documentos {
		x := documento{ID: idDe(tid, "documento:"+d.Clave), Tipo: d.Tipo, Establecimiento: ids.Establecimientos[d.AlmacenID],
			MotivoCodigo: codigoMotivo, Motivo: d.Motivo, Origen: origenLegado, CreadoPor: ids.Usuarios[d.UsuarioID]}
		if x.CreadoPor == "" {
			x.CreadoPor = ActorMigracion
		}
		fecha := ""
		if d.RegistradoEn != nil {
			x.CreadoEn = d.RegistradoEn.UTC().Truncate(time.Microsecond)
			fecha = fechaLima(x.CreadoEn)
		}
		f.documentos[x.ID] = x
		for _, m := range d.Movimientos {
			clave := fmt.Sprintf("movimiento:%d", m.LegacyID)
			if m.LegacyID == 0 {
				clave = fmt.Sprintf("movimiento:%s:%d", d.Clave, m.ProductoID)
			}
			y := movimiento{ID: idDe(tid, clave), Documento: x.ID, Tipo: d.Tipo, Producto: ids.Productos[m.ProductoID], Establecimiento: x.Establecimiento,
				Lote: lotes[m.LoteID], Cantidad: m.Cantidad, Saldo: m.Saldo, Costo: m.Costo, Promedio: m.Costo, FechaNegocio: fecha, RegistradoEn: x.CreadoEn}
			f.movimientos[y.ID] = y
		}
	}
	for _, c := range e.Costos {
		u := ids.Unidades[c.DetalleID]
		f.costos[u] = costo{Unidad: u, Producto: ids.Productos[c.ProductoID], Costo: c.Costo}
	}
	return f
}

// fechar con la hora de la carga lo que no tiene fecha en el legado.
func (f filas) fechar(ahora time.Time) {
	ahora = ahora.UTC().Truncate(time.Microsecond)
	for k, l := range f.lotes {
		if l.Ingreso == "" {
			l.Ingreso = fechaLima(ahora)
			f.lotes[k] = l
		}
	}
	for k, d := range f.documentos {
		if d.CreadoEn.IsZero() {
			d.CreadoEn = ahora
			f.documentos[k] = d
		}
	}
	for k, m := range f.movimientos {
		if m.RegistradoEn.IsZero() {
			m.RegistradoEn, m.FechaNegocio = ahora, fechaLima(ahora)
			f.movimientos[k] = m
		}
	}
}

// diferencias entre lo que hay en la BD y lo que pide el plan (f).
func (f filas) diferencias(hay filas) []string {
	var out []string
	out = append(out, comparar("existencia", f.existencias, hay.existencias, nil)...)
	out = append(out, comparar("lote", f.lotes, hay.lotes, func(q *lote, h lote) {
		if q.Ingreso == "" {
			q.Ingreso = h.Ingreso
		}
	})...)
	out = append(out, comparar("documento", f.documentos, hay.documentos, func(q *documento, h documento) {
		q.CreadoPor = h.CreadoPor
		if q.CreadoEn.IsZero() {
			q.CreadoEn = h.CreadoEn
		}
	})...)
	out = append(out, comparar("movimiento", f.movimientos, hay.movimientos, func(q *movimiento, h movimiento) {
		if q.RegistradoEn.IsZero() {
			q.RegistradoEn, q.FechaNegocio = h.RegistradoEn, h.FechaNegocio
		}
	})...)
	return append(out, comparar("costo de reposición", f.costos, hay.costos, nil)...)
}

// comparar dos conjuntos de filas; completar copia de la BD lo que el plan no fija.
func comparar[K, V comparable](que string, quiere, hay map[K]V, completar func(*V, V)) []string {
	var out []string
	for k, q := range quiere {
		h, ok := hay[k]
		if !ok {
			out = append(out, fmt.Sprintf("falta %s %+v", que, q))
			continue
		}
		if completar != nil {
			completar(&q, h)
		}
		if h != q {
			out = append(out, fmt.Sprintf("%s: en la BD %+v, se esperaba %+v", que, h, q))
		}
	}
	for k, h := range hay {
		if _, ok := quiere[k]; !ok {
			out = append(out, fmt.Sprintf("%s creado en la v2: %+v", que, h))
		}
	}
	slices.Sort(out)
	return out
}

// leerFilas todas las del tenant (RLS).
func leerFilas(ctx context.Context, tx pgx.Tx) (filas, error) {
	f := nuevasFilas()
	return f, errors.Join(
		leer(ctx, tx, f.existencias, `SELECT producto_id, establecimiento_id, trim_scale(fisico)::text, trim_scale(reservado)::text,
       coalesce(trim_scale(costo_promedio)::text, '') FROM existencias`, func(x existencia) claveV2 { return claveV2{x.Producto, x.Establecimiento} }),
		leer(ctx, tx, f.lotes, `SELECT id, producto_id, establecimiento_id, codigo, fecha_ingreso::text, coalesce(fecha_vencimiento::text, ''),
       trim_scale(fisico)::text, trim_scale(reservado)::text, orden, activo, coalesce(legacy_id, 0)::bigint FROM lotes`, func(x lote) uuid.UUID { return x.ID }),
		leer(ctx, tx, f.documentos, `SELECT id, tipo, establecimiento_id, coalesce(motivo_codigo, ''), coalesce(motivo, ''), origen,
       coalesce(creado_por, ''), creado_en FROM documentos_movimiento`, func(x documento) uuid.UUID { return x.ID }),
		leer(ctx, tx, f.movimientos, `SELECT id, documento_id, tipo, producto_id, establecimiento_id,
       coalesce(lote_id, '00000000-0000-0000-0000-000000000000'), trim_scale(cantidad_base)::text, trim_scale(saldo_base)::text,
       coalesce(trim_scale(costo_unitario)::text, ''), coalesce(trim_scale(costo_promedio_resultante)::text, ''), fecha_negocio::text, registrado_en
  FROM movimientos`, func(x movimiento) uuid.UUID { return x.ID }),
		leer(ctx, tx, f.costos, `SELECT producto_unidad_id, producto_id, trim_scale(costo)::text FROM costos_reposicion`, func(x costo) uuid.UUID { return x.Unidad }),
	)
}

func leer[K comparable, V any](ctx context.Context, tx pgx.Tx, dest map[K]V, sql string, clave func(V) K) error {
	rows, err := tx.Query(ctx, sql)
	if err != nil {
		return err
	}
	xs, err := pgx.CollectRows(rows, pgx.RowToStructByPos[V])
	for _, x := range xs {
		// pgx da la hora local; las filas se comparan en UTC.
		switch y := any(&x).(type) {
		case *documento:
			y.CreadoEn = y.CreadoEn.UTC()
		case *movimiento:
			y.RegistradoEn = y.RegistradoEn.UTC()
		}
		dest[clave(x)] = x
	}
	return err
}

// meses (primer día, UTC) de las particiones que necesita el kardex.
func (f filas) meses() []string {
	out := map[string]bool{}
	for _, m := range f.movimientos {
		if !m.RegistradoEn.IsZero() {
			out[m.RegistradoEn.Format("2006-01")+"-01"] = true
		}
	}
	return slices.Sorted(maps.Keys(out))
}

// resumir a lo sumo n textos.
func resumir(xs []string, n int) string {
	if len(xs) <= n {
		return strings.Join(xs, "; ")
	}
	return fmt.Sprintf("%s; y %d más", strings.Join(xs[:n], "; "), len(xs)-n)
}
