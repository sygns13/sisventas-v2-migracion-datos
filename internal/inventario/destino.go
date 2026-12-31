package inventario

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sygns13/sisventas-v2-libs-go/datos"
	"github.com/sygns13/sisventas-v2-libs-go/tenant"
)

// TipoSnapshot: evento que encola el servicio (design §5).
const TipoSnapshot = "pe.sisventas.inventario.InventarioSnapshot.v1"

// IDs v2 de un tenant, por legacy_id.
type IDs struct {
	Establecimientos map[int64]uuid.UUID
	Productos        map[int64]uuid.UUID
	Unidades         map[int64]uuid.UUID // detalle_unidad_productos.id del almacén 0
	Usuarios         map[int64]string    // users.id → sub
}

// Origen de los ids: las BD de Organización y Catálogo ya cargadas (rol de la
// app con RLS; solo SELECT).
type Origen struct{ Organizacion, Catalogo *pgxpool.Pool }

// IDs lee los del tenant.
func (o *Origen) IDs(ctx context.Context, tid uuid.UUID) (IDs, error) {
	var out IDs
	ctx = tenant.With(ctx, tid)
	return out, errors.Join(
		leerIDs(ctx, o.Organizacion, "establecimientos de Organización", `SELECT legacy_id::bigint, id FROM establecimientos WHERE legacy_id IS NOT NULL`, &out.Establecimientos),
		leerIDs(ctx, o.Organizacion, "usuarios de Organización", `SELECT legacy_id::bigint, id FROM usuarios_empresa WHERE legacy_id IS NOT NULL`, &out.Usuarios),
		leerIDs(ctx, o.Catalogo, "productos de Catálogo", `SELECT legacy_id::bigint, id FROM productos WHERE legacy_id IS NOT NULL`, &out.Productos),
		leerIDs(ctx, o.Catalogo, "unidades de Catálogo", `SELECT legacy_id::bigint, id FROM producto_unidades WHERE legacy_id IS NOT NULL`, &out.Unidades))
}

func leerIDs[T any](ctx context.Context, pool *pgxpool.Pool, que, sql string, dest *map[int64]T) error {
	err := datos.InTenantTx(ctx, pool, func(tx pgx.Tx) error {
		m := map[int64]T{}
		rows, err := tx.Query(ctx, sql)
		if err != nil {
			return err
		}
		var (
			l  int64
			id T
		)
		if _, err = pgx.ForEachRow(rows, []any{&l, &id}, func() error { m[l] = id; return nil }); err != nil {
			return err
		}
		*dest = m
		return nil
	})
	if err != nil {
		return fmt.Errorf("%s: %w", que, err)
	}
	return nil
}

// comprobar que todo lo que usa el plan ya está en Organización y Catálogo.
// Un usuario puede faltar: sus movimientos quedan a nombre de la migración.
func (ids IDs) comprobar(e EmpresaPlan) error {
	faltan := map[string]bool{}
	for _, x := range e.Existencias { // todo lote y movimiento tiene su existencia
		if ids.Establecimientos[x.AlmacenID] == uuid.Nil {
			faltan[fmt.Sprintf("almacén %d", x.AlmacenID)] = true
		}
		if ids.Productos[x.ProductoID] == uuid.Nil {
			faltan[fmt.Sprintf("producto %d", x.ProductoID)] = true
		}
	}
	for _, c := range e.Costos {
		if ids.Unidades[c.DetalleID] == uuid.Nil || ids.Productos[c.ProductoID] == uuid.Nil {
			faltan[fmt.Sprintf("unidad de venta %d", c.DetalleID)] = true
		}
	}
	if len(faltan) == 0 {
		return nil
	}
	return fmt.Errorf("faltan en la v2: %s (ejecute antes `task organizacion` y `task catalogo`)", strings.Join(slices.Sorted(maps.Keys(faltan)), ", "))
}

// Cambios: filas creadas en la BD (0 en una reejecución). El kardex es
// inmutable: la recarga compara, nunca actualiza.
type Cambios struct {
	Existencias int `json:"existencias"`
	Lotes       int `json:"lotes"`
	Documentos  int `json:"documentos"`
	Movimientos int `json:"movimientos"`
	Costos      int `json:"costos_reposicion"`
	Activados   int `json:"tenants_activados"`
}

// Total de escrituras.
func (c Cambios) Total() int {
	return c.Existencias + c.Lotes + c.Documentos + c.Movimientos + c.Costos + c.Activados
}

func (c *Cambios) sumar(o Cambios) {
	c.Existencias += o.Existencias
	c.Lotes += o.Lotes
	c.Documentos += o.Documentos
	c.Movimientos += o.Movimientos
	c.Costos += o.Costos
	c.Activados += o.Activados
}

// Destino: la BD de Inventario con el rol de la app (sin BYPASSRLS): cada
// tenant se carga en su transacción con app.tenant_id fijado (ADR-017 punto 3,
// ADR-005).
type Destino struct{ Pool *pgxpool.Pool }

const pideVaciar = "no se cargó nada de la empresa; para recargar desde el legado use `task inventario:vaciar`"

// CargarEmpresa carga el inventario de una empresa en una transacción del
// tenant (todo o nada) y lo pone ACTIVO: el stock del legado hace de conteo
// inicial (R593). Si ya está cargado y es igual al plan, no escribe nada; si
// difiere (cambió el legado o hubo movimientos en la v2), falla.
func (d *Destino) CargarEmpresa(ctx context.Context, tid uuid.UUID, e EmpresaPlan, ids IDs) (Cambios, error) {
	var out Cambios
	if err := ids.comprobar(e); err != nil {
		return out, err
	}
	quiere := e.filas(tid, ids)
	// Fuera de la transacción: adjuntar una partición bloquea el kardex de todos.
	for _, mes := range quiere.meses() {
		if _, err := d.Pool.Exec(ctx, `SELECT crear_particion_movimientos($1::text::date)`, mes); err != nil {
			return out, fmt.Errorf("partición de %s: %w", mes, err)
		}
	}
	err := datos.InTenantTx(tenant.With(ctx, tid), d.Pool, func(tx pgx.Tx) error {
		out = Cambios{}
		// El primer candado del servicio: ningún movimiento, conteo ni cambio de módulo a la vez.
		var (
			estado string
			ahora  time.Time
			ajenas int
		)
		err := tx.QueryRow(ctx, `SELECT estado, now() FROM estado_tenant FOR UPDATE`).Scan(&estado, &ahora)
		if errors.Is(err, pgx.ErrNoRows) {
			return errors.New("el servicio de inventario todavía no conoce la empresa: ejecute antes `task organizacion` y espere sus eventos")
		}
		if err != nil {
			return err
		}
		if estado == "APAGADO" {
			return errors.New("el módulo INVENTARIO está apagado en la empresa: enciéndalo en Organización")
		}
		if err := tx.QueryRow(ctx, `SELECT (SELECT count(*) FROM reservas) + (SELECT count(*) FROM conteo_inicial_lineas)
     + (SELECT count(*) FROM eventos_omitidos WHERE productos IS NOT NULL)`).Scan(&ajenas); err != nil {
			return err
		}
		hay, err := leerFilas(ctx, tx)
		if err != nil {
			return fmt.Errorf("leer el inventario: %w", err)
		}
		if hay.total() > 0 {
			if difs := quiere.diferencias(hay); len(difs) > 0 {
				return fmt.Errorf("el inventario de la v2 no es el del legado (%d diferencias: %s); %s", len(difs), resumir(difs, 5), pideVaciar)
			}
			if estado != "ACTIVO" {
				return fmt.Errorf("el módulo se apagó y volvió a encender en la v2 (%s): cierre el conteo inicial; %s", estado, pideVaciar)
			}
			return nil
		}
		if ajenas > 0 {
			return fmt.Errorf("la empresa ya tiene reservas, conteos o eventos omitidos en la v2; %s", pideVaciar)
		}
		quiere.fechar(ahora)
		if out, err = insertar(ctx, tx, tid, quiere); err != nil {
			return err
		}
		return activar(ctx, tx, &out)
	})
	return out, err
}

// activar como el cierre del último conteo del servicio (ActivarInventario). El
// estado viaja en el snapshot: la migración no escribe el outbox (R242).
func activar(ctx context.Context, tx pgx.Tx, out *Cambios) error {
	tag, err := tx.Exec(ctx, `UPDATE estado_tenant SET estado = 'ACTIVO', version = version + 1 WHERE estado = 'INICIALIZANDO'`)
	if err != nil {
		return err
	}
	out.Activados = int(tag.RowsAffected())
	_, err = tx.Exec(ctx, `DELETE FROM conteo_inicial`)
	return err
}

func insertar(ctx context.Context, tx pgx.Tx, tid uuid.UUID, f filas) (Cambios, error) {
	var c Cambios
	for _, p := range []struct {
		que   string
		n     *int
		filas any
		sql   string
	}{
		{"existencias", &c.Existencias, valores(f.existencias), `INSERT INTO existencias (tenant_id, producto_id, establecimiento_id, fisico, costo_promedio, version)
SELECT $1, x.producto_id, x.establecimiento_id, x.fisico, nullif(x.costo_promedio, '')::numeric, 1
  FROM jsonb_to_recordset($2::jsonb) AS x(producto_id uuid, establecimiento_id uuid, fisico numeric, costo_promedio text)`},
		{"lotes", &c.Lotes, valores(f.lotes), `INSERT INTO lotes (id, tenant_id, producto_id, establecimiento_id, codigo, fecha_ingreso, fecha_vencimiento, fisico, orden, activo, origen, legacy_id)
SELECT x.id, $1, x.producto_id, x.establecimiento_id, x.codigo, x.fecha_ingreso, nullif(x.fecha_vencimiento, '')::date, x.fisico, x.orden, x.activo,
       'LEGADO', nullif(x.legacy_id, 0)
  FROM jsonb_to_recordset($2::jsonb) AS x(id uuid, producto_id uuid, establecimiento_id uuid, codigo text, fecha_ingreso date, fecha_vencimiento text,
       fisico numeric, orden integer, activo boolean, legacy_id integer)`},
		{"documentos", &c.Documentos, valores(f.documentos), `INSERT INTO documentos_movimiento (id, tenant_id, tipo, establecimiento_id, motivo_codigo, motivo, origen, creado_por, creado_en)
SELECT x.id, $1, x.tipo, x.establecimiento_id, x.motivo_codigo, x.motivo, 'LEGADO', x.creado_por, x.creado_en
  FROM jsonb_to_recordset($2::jsonb) AS x(id uuid, tipo text, establecimiento_id uuid, motivo_codigo text, motivo text, creado_por text, creado_en timestamptz)`},
		{"movimientos", &c.Movimientos, valores(f.movimientos), `INSERT INTO movimientos (id, tenant_id, documento_id, tipo, producto_id, establecimiento_id, lote_id, cantidad_base, saldo_base,
       costo_unitario, costo_promedio_resultante, fecha_negocio, registrado_en)
SELECT x.id, $1, x.documento_id, x.tipo, x.producto_id, x.establecimiento_id, nullif(x.lote_id, '00000000-0000-0000-0000-000000000000'),
       x.cantidad_base, x.saldo_base, nullif(x.costo_unitario, '')::numeric, nullif(x.costo_promedio_resultante, '')::numeric, x.fecha_negocio, x.registrado_en
  FROM jsonb_to_recordset($2::jsonb) AS x(id uuid, documento_id uuid, tipo text, producto_id uuid, establecimiento_id uuid, lote_id uuid,
       cantidad_base numeric, saldo_base numeric, costo_unitario text, costo_promedio_resultante text, fecha_negocio date, registrado_en timestamptz)`},
		{"costos de reposición", &c.Costos, valores(f.costos), `INSERT INTO costos_reposicion (tenant_id, producto_id, producto_unidad_id, costo)
SELECT $1, x.producto_id, x.producto_unidad_id, x.costo
  FROM jsonb_to_recordset($2::jsonb) AS x(producto_id uuid, producto_unidad_id uuid, costo numeric)`},
	} {
		b, err := json.Marshal(p.filas)
		if err != nil {
			return c, err
		}
		tag, err := tx.Exec(ctx, p.sql, tid, string(b))
		if err != nil {
			return c, fmt.Errorf("%s: %w", p.que, err)
		}
		*p.n = int(tag.RowsAffected())
	}
	return c, nil
}

// valores en un slice nunca nulo (json "[]").
func valores[K comparable, V any](m map[K]V) []V {
	return slices.AppendSeq(make([]V, 0, len(m)), maps.Values(m))
}
