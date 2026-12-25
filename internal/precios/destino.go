package precios

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sygns13/sisventas-v2-libs-go/datos"
	"github.com/sygns13/sisventas-v2-libs-go/tenant"
)

const (
	// ActorMigracion: creado_por y actualizado_por de lo que escribe la carga.
	ActorMigracion = "svc-migracion"
	// TipoSnapshot: evento que encola el servicio (design §5).
	TipoSnapshot = "pe.sisventas.precios.PreciosSnapshot.v1"
)

// Unidad de venta en la v2.
type Unidad struct{ ID, ProductoID uuid.UUID }

// IDs v2 de un tenant, por legacy_id.
type IDs struct {
	Establecimientos map[int64]uuid.UUID
	Unidades         map[int64]Unidad // detalle_unidad_productos.id del almacén 0
}

// Origen de los ids: las BD de Organización y Catálogo ya cargadas (rol de la
// app con RLS; solo SELECT).
type Origen struct{ Organizacion, Catalogo *pgxpool.Pool }

// IDs lee los del tenant.
func (o *Origen) IDs(ctx context.Context, tid uuid.UUID) (IDs, error) {
	out := IDs{Establecimientos: map[int64]uuid.UUID{}, Unidades: map[int64]Unidad{}}
	ctx = tenant.With(ctx, tid)
	leer := func(pool *pgxpool.Pool, sql string, dest []any, fila func()) error {
		return datos.InTenantTx(ctx, pool, func(tx pgx.Tx) error {
			rows, err := tx.Query(ctx, sql)
			if err != nil {
				return err
			}
			_, err = pgx.ForEachRow(rows, dest, func() error { fila(); return nil })
			return err
		})
	}
	var (
		l int64
		e uuid.UUID
		u Unidad
	)
	if err := leer(o.Organizacion, `SELECT legacy_id, id FROM establecimientos WHERE legacy_id IS NOT NULL`, []any{&l, &e},
		func() { out.Establecimientos[l] = e }); err != nil {
		return out, fmt.Errorf("establecimientos de Organización: %w", err)
	}
	if err := leer(o.Catalogo, `SELECT legacy_id, id, producto_id FROM producto_unidades WHERE legacy_id IS NOT NULL`,
		[]any{&l, &u.ID, &u.ProductoID}, func() { out.Unidades[l] = u }); err != nil {
		return out, fmt.Errorf("unidades de Catálogo: %w", err)
	}
	return out, nil
}

// comprobar que todo lo que usa el plan ya está en Organización y Catálogo.
func (ids IDs) comprobar(e EmpresaPlan) error {
	var faltan []string
	for _, l := range e.Listas {
		if l.AlmacenID != nil && ids.Establecimientos[*l.AlmacenID] == uuid.Nil {
			faltan = append(faltan, fmt.Sprintf("almacén %d", *l.AlmacenID))
		}
		for _, it := range l.Items {
			if ids.Unidades[it.UnidadID].ID == uuid.Nil {
				faltan = append(faltan, fmt.Sprintf("unidad de venta %d", it.UnidadID))
			}
		}
	}
	if len(faltan) == 0 {
		return nil
	}
	return fmt.Errorf("faltan en la v2: %s (ejecute antes `task organizacion` y `task catalogo`)", strings.Join(faltan, ", "))
}

// Destino: la BD de Precios con el rol de la app (sin BYPASSRLS): cada tenant
// se carga en su transacción con app.tenant_id fijado (ADR-017 punto 3,
// ADR-005).
type Destino struct{ Pool *pgxpool.Pool }

// cabecera: columnas comparables de una lista ("" = NULL).
type cabecera struct {
	Nombre           string
	Moneda           string
	IncluyeImpuesto  bool
	Predeterminada   bool
	DerivarPorFactor bool
	Redondeo         string
	Desde, Hasta     string
	Activo           bool
	Establecimientos string // ids ordenados, separados por comas
}

func (l ListaPlan) cabecera(ids IDs) cabecera {
	c := cabecera{Nombre: l.Nombre, Moneda: "PEN", IncluyeImpuesto: true, Predeterminada: l.Predeterminada,
		DerivarPorFactor: l.DerivarPorFactor, Redondeo: "TRUNCAR_2", Desde: l.VigenteDesde, Activo: true}
	if l.AlmacenID != nil {
		c.Establecimientos = ids.Establecimientos[*l.AlmacenID].String()
	}
	return c
}

type lista struct {
	id  uuid.UUID
	ref string
	cab cabecera
}

// leerListas todas las del tenant; con bloquear, hasta el fin de la
// transacción (nadie cambia sus ítems mientras tanto).
func leerListas(ctx context.Context, tx pgx.Tx, bloquear bool) ([]lista, error) {
	q := `SELECT l.id, coalesce(l.legacy_ref, ''), l.nombre, l.moneda, l.incluye_impuesto, l.predeterminada, l.derivar_por_factor,
       l.redondeo_derivado, l.vigente_desde::text, coalesce(l.vigente_hasta::text, ''), l.activo,
       array_to_string(ARRAY(SELECT e.establecimiento_id FROM lista_establecimientos e WHERE e.lista_id = l.id ORDER BY 1), ',')
FROM listas_precios l ORDER BY l.id`
	if bloquear {
		q += " FOR UPDATE OF l"
	}
	rows, err := tx.Query(ctx, q)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (lista, error) {
		var x lista
		c := &x.cab
		return x, r.Scan(&x.id, &x.ref, &c.Nombre, &c.Moneda, &c.IncluyeImpuesto, &c.Predeterminada, &c.DerivarPorFactor, &c.Redondeo,
			&c.Desde, &c.Hasta, &c.Activo, &c.Establecimientos)
	})
}

// Cambios: escrituras en la BD (0 en una reejecución sin cambios).
type Cambios struct {
	ListasCreadas      int `json:"listas_creadas"`
	ListasActualizadas int `json:"listas_actualizadas"`
	ItemsCreados       int `json:"items_creados"`
	ItemsActualizados  int `json:"items_actualizados"`
}

// Total de escrituras.
func (c Cambios) Total() int {
	return c.ListasCreadas + c.ListasActualizadas + c.ItemsCreados + c.ItemsActualizados
}

func (c *Cambios) sumar(o Cambios) {
	c.ListasCreadas += o.ListasCreadas
	c.ListasActualizadas += o.ListasActualizadas
	c.ItemsCreados += o.ItemsCreados
	c.ItemsActualizados += o.ItemsActualizados
}

// CargaEmpresa: resultado de un tenant.
type CargaEmpresa struct {
	Cambios Cambios
	Listas  map[string]uuid.UUID // legacy_ref → id v2
}

// CargarEmpresa aplica el plan de una empresa en una transacción del tenant
// (todo o nada). Idempotente: inserta lo que falta y devuelve lo que difiere a
// los valores del legado (R243). Las listas e ítems creados en la v2 se
// conservan; si una de esas listas choca con las del plan, no carga nada.
func (d *Destino) CargarEmpresa(ctx context.Context, tid uuid.UUID, e EmpresaPlan, ids IDs) (CargaEmpresa, error) {
	var out CargaEmpresa
	if err := ids.comprobar(e); err != nil {
		return out, err
	}
	err := datos.InTenantTx(tenant.With(ctx, tid), d.Pool, func(tx pgx.Tx) error {
		out = CargaEmpresa{Listas: map[string]uuid.UUID{}}
		// Mismo candado que los cambios de cabecera del servicio (listas::cambiar).
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('precios.listas:' || $1, 0))`, tid.String()); err != nil {
			return err
		}
		hay, err := leerListas(ctx, tx, true)
		if err != nil {
			return fmt.Errorf("leer las listas: %w", err)
		}
		if err := conflictos(hay, e, ids); err != nil {
			return err
		}
		if err := soltarNombres(ctx, tx, hay, e); err != nil {
			return err
		}
		for _, l := range e.Listas {
			if err := cargarLista(ctx, tx, tid, l, e.OrigenFecha, hay, ids, &out); err != nil {
				return fmt.Errorf("lista %q: %w", l.Nombre, err)
			}
		}
		return nil
	})
	return out, err
}

// conflictos con lo que se creó o cambió en la v2 (R498): otra lista
// predeterminada, el mismo nombre, otra lista activa del mismo establecimiento
// (R456) o una lista migrada que ya no incluye el IGV (sus precios pasarían a
// significar otra cosa, R460).
func conflictos(hay []lista, e EmpresaPlan, ids IDs) error {
	plan := map[string]ListaPlan{}
	for _, l := range e.Listas {
		plan[l.Ref] = l
	}
	var errs []error
	for _, h := range hay {
		p, migrada := plan[h.ref]
		if h.cab.Predeterminada && h.ref != RefGeneral {
			errs = append(errs, fmt.Errorf("la lista predeterminada es %q, no la migrada", h.cab.Nombre))
		}
		if migrada {
			if !h.cab.IncluyeImpuesto {
				errs = append(errs, fmt.Errorf("la lista migrada %q ya no incluye el IGV", p.Nombre))
			}
			continue
		}
		for _, l := range e.Listas {
			if strings.EqualFold(h.cab.Nombre, l.Nombre) {
				errs = append(errs, fmt.Errorf("ya hay otra lista llamada %q", h.cab.Nombre))
			}
			if l.AlmacenID != nil && h.cab.Activo && (h.cab.Hasta == "" || h.cab.Hasta >= l.VigenteDesde) &&
				slices.Contains(strings.Split(h.cab.Establecimientos, ","), ids.Establecimientos[*l.AlmacenID].String()) {
				errs = append(errs, fmt.Errorf("el establecimiento de %q ya tiene otra lista activa: %q", l.Nombre, h.cab.Nombre))
			}
		}
	}
	if len(errs) == 0 {
		return nil
	}
	return fmt.Errorf("no se cargó nada de la empresa; corríjalo en la v2 o use `task precios:vaciar`: %w", errors.Join(errs...))
}

func buscar(hay []lista, ref string) *lista {
	i := slices.IndexFunc(hay, func(l lista) bool { return l.ref == ref })
	if i < 0 {
		return nil
	}
	return &hay[i]
}

// soltarNombres deja con un nombre provisional a las listas migradas que se
// renombraron: así dos que se lo intercambiaron no chocan con listas_nombre.
func soltarNombres(ctx context.Context, tx pgx.Tx, hay []lista, e EmpresaPlan) error {
	var ids []uuid.UUID
	for _, l := range e.Listas {
		if h := buscar(hay, l.Ref); h != nil && h.cab.Nombre != l.Nombre {
			ids = append(ids, h.id)
		}
	}
	if len(ids) == 0 {
		return nil
	}
	_, err := tx.Exec(ctx, `UPDATE listas_precios SET nombre = 'migracion:' || id WHERE id = ANY($1)`, ids)
	return err
}

func cargarLista(ctx context.Context, tx pgx.Tx, tid uuid.UUID, l ListaPlan, origenFecha string, hay []lista, ids IDs, out *CargaEmpresa) error {
	quiere := l.cabecera(ids)
	var id uuid.UUID
	if h := buscar(hay, l.Ref); h != nil {
		id = h.id
		if origenFecha == origenCorrida {
			quiere.Desde = h.cab.Desde // no cambia con cada corrida
		}
		if h.cab != quiere {
			out.Cambios.ListasActualizadas++
			if _, err := tx.Exec(ctx, `UPDATE listas_precios SET nombre = $2, moneda = $3, incluye_impuesto = $4, predeterminada = $5,
       derivar_por_factor = $6, redondeo_derivado = $7, vigente_desde = $8::text::date, vigente_hasta = NULL, activo = $9,
       version = version + 1, actualizado_en = now(), actualizado_por = $10
WHERE id = $1`, id, quiere.Nombre, quiere.Moneda, quiere.IncluyeImpuesto, quiere.Predeterminada, quiere.DerivarPorFactor, quiere.Redondeo,
				quiere.Desde, quiere.Activo, ActorMigracion); err != nil {
				return err
			}
		}
	} else {
		var err error
		if id, err = uuid.NewV7(); err != nil {
			return err
		}
		out.Cambios.ListasCreadas++
		if _, err := tx.Exec(ctx, `INSERT INTO listas_precios (id, tenant_id, legacy_ref, nombre, moneda, incluye_impuesto, predeterminada,
       derivar_por_factor, redondeo_derivado, vigente_desde, activo, creado_por, actualizado_por)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10::text::date, $11, $12, $12)`, id, tid, l.Ref, quiere.Nombre, quiere.Moneda,
			quiere.IncluyeImpuesto, quiere.Predeterminada, quiere.DerivarPorFactor, quiere.Redondeo, quiere.Desde, quiere.Activo, ActorMigracion); err != nil {
			return err
		}
	}
	out.Listas[l.Ref] = id
	if err := asignar(ctx, tx, tid, id, l, ids); err != nil {
		return fmt.Errorf("establecimientos: %w", err)
	}
	return cargarItems(ctx, tx, tid, id, l.Items, ids, &out.Cambios)
}

// asignar deja la lista con el establecimiento del plan (ninguno = todos).
func asignar(ctx context.Context, tx pgx.Tx, tid, id uuid.UUID, l ListaPlan, ids IDs) error {
	quedan := []uuid.UUID{}
	if l.AlmacenID != nil {
		quedan = append(quedan, ids.Establecimientos[*l.AlmacenID])
	}
	if _, err := tx.Exec(ctx, `DELETE FROM lista_establecimientos WHERE lista_id = $1 AND establecimiento_id <> ALL($2)`, id, quedan); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, `INSERT INTO lista_establecimientos (tenant_id, lista_id, establecimiento_id)
SELECT $1, $2, e FROM unnest($3::uuid[]) AS e ON CONFLICT DO NOTHING`, tid, id, quedan)
	return err
}

// cargarItems: como listas::guardar_items del servicio; solo cambian de
// versión los que tienen otro valor. Un ítem quitado en la v2 (valor NULL)
// vuelve con el precio del legado.
func cargarItems(ctx context.Context, tx pgx.Tx, tid, lista uuid.UUID, items []ItemPlan, ids IDs, c *Cambios) error {
	n := len(items)
	idsNuevos, productos, unidades, valores := make([]uuid.UUID, n), make([]uuid.UUID, n), make([]uuid.UUID, n), make([]string, n)
	for i, it := range items {
		id, err := uuid.NewV7()
		if err != nil {
			return err
		}
		u := ids.Unidades[it.UnidadID]
		idsNuevos[i], productos[i], unidades[i], valores[i] = id, u.ProductoID, u.ID, it.Valor
	}
	rows, err := tx.Query(ctx, `INSERT INTO items_lista AS i (id, tenant_id, lista_id, producto_id, producto_unidad_id, valor, actualizado_por)
SELECT e.id, $1, $2, e.producto, e.unidad, e.valor::numeric, $7
FROM unnest($3::uuid[], $4::uuid[], $5::uuid[], $6::text[]) AS e (id, producto, unidad, valor)
ORDER BY e.unidad
ON CONFLICT (lista_id, producto_unidad_id) DO UPDATE
   SET valor = EXCLUDED.valor, version = i.version + 1, actualizado_en = now(), actualizado_por = EXCLUDED.actualizado_por
 WHERE i.valor IS DISTINCT FROM EXCLUDED.valor
RETURNING i.version = 1`, tid, lista, idsNuevos, productos, unidades, valores, ActorMigracion)
	if err != nil {
		return err
	}
	var nuevo bool
	_, err = pgx.ForEachRow(rows, []any{&nuevo}, func() error {
		if nuevo { // un ítem actualizado queda en la versión 2 o más
			c.ItemsCreados++
		} else {
			c.ItemsActualizados++
		}
		return nil
	})
	return err
}
