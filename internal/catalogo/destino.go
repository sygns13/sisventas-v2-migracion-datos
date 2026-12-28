package catalogo

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sygns13/sisventas-v2-libs-go/datos"
	"github.com/sygns13/sisventas-v2-libs-go/tenant"
)

// Auditoría de la carga (R319): mismas acciones y entidades que el servicio
// (catalogo/internal/aplicacion/vistas.go), con actor svc-migracion.
const (
	ActorMigracion  = "svc-migracion"
	accionCrear     = "CREAR"
	accionModificar = "MODIFICAR"
	entidadUnidad   = "unidad_medida"
	entidadProducto = "producto"
	// TipoSnapshot: evento que encola el servicio (design §4).
	TipoSnapshot = "pe.sisventas.catalogo.CatalogoSnapshot.v1"
)

// tablaMaestro: tabla v2 de un maestro y su entidad en la auditoría.
type tablaMaestro struct{ nombre, entidad string }

var (
	tablaCategorias     = tablaMaestro{"categorias", "categoria"}
	tablaMarcas         = tablaMaestro{"marcas", "marca"}
	tablaPresentaciones = tablaMaestro{"presentaciones", "presentacion"}
)

// Destino: la BD de Catálogo con el rol de la app (sin BYPASSRLS): cada
// tenant se carga en su transacción con app.tenant_id fijado (ADR-017 punto
// 3, ADR-005).
type Destino struct {
	Pool    *pgxpool.Pool
	NuevoID func() (uuid.UUID, error) // nil = uuid.NewV7
}

func (d *Destino) id() (uuid.UUID, error) {
	if d.NuevoID != nil {
		return d.NuevoID()
	}
	return uuid.NewV7()
}

// Catalogo lee los catálogos SUNAT 03 y 07 de la BD destino (los mismos
// contra los que validan las FK).
func (d *Destino) Catalogo(ctx context.Context) (Catalogo, error) {
	c := Catalogo{Unidades: map[string]bool{}, Afectaciones: map[string]bool{}}
	var (
		codigo string
		activo bool
	)
	rows, err := d.Pool.Query(ctx, `SELECT codigo, activo FROM unidades_sunat`)
	if err != nil {
		return c, fmt.Errorf("catálogo SUNAT 03: %w", err)
	}
	if _, err := pgx.ForEachRow(rows, []any{&codigo, &activo}, func() error { c.Unidades[codigo] = activo; return nil }); err != nil {
		return c, fmt.Errorf("catálogo SUNAT 03: %w", err)
	}
	rows, err = d.Pool.Query(ctx, `SELECT codigo FROM afectaciones_igv`)
	if err != nil {
		return c, fmt.Errorf("catálogo SUNAT 07: %w", err)
	}
	if _, err := pgx.ForEachRow(rows, []any{&codigo}, func() error { c.Afectaciones[codigo] = true; return nil }); err != nil {
		return c, fmt.Errorf("catálogo SUNAT 07: %w", err)
	}
	if len(c.Unidades) == 0 || len(c.Afectaciones) == 0 {
		return c, errors.New("catálogos SUNAT vacíos: ¿la BD de catalogo está migrada?")
	}
	return c, nil
}

// Filas comparables ("" = NULL en los opcionales). Lo que el legado no tiene
// (icbper, codigo_tasa, codigo_producto_sunat) no se compara ni se pisa.
type maestroFila struct {
	Nombre string `json:"nombre"`
	Activo bool   `json:"activo"`
}

type unidadFila struct {
	Nombre         string `json:"nombre"`
	Abreviatura    string `json:"abreviatura"`
	CodigoSunat    string `json:"codigoSunat"`
	FactorSugerido string `json:"factorSugerido,omitempty"`
	Activo         bool   `json:"activo"`
}

type productoFila struct {
	Codigo         string `json:"codigo"`
	Nombre         string `json:"nombre"`
	Descripcion    string `json:"descripcion,omitempty"`
	CategoriaID    string `json:"categoriaId"`
	MarcaID        string `json:"marcaId,omitempty"`
	PresentacionID string `json:"presentacionId,omitempty"`
	AfectacionIGV  string `json:"afectacionIgv"`
	ISCSistema     string `json:"iscSistema,omitempty"`
	ISCTasa        string `json:"iscTasa,omitempty"`
	ISCMonto       string `json:"iscMonto,omitempty"`
	ControlaLotes  bool   `json:"controlaLotes"`
	StockMinimo    string `json:"stockMinimo,omitempty"`
	Ubicacion      string `json:"ubicacion,omitempty"`
	Activo         bool   `json:"activo"`
}

type ventaFila struct {
	UnidadMedidaID string `json:"unidadMedidaId"`
	Factor         string `json:"factor"`
	EsBase         bool   `json:"esBase"`
	CodigoBarras   string `json:"codigoBarras,omitempty"`
	Activo         bool   `json:"activo"`
}

// actual: una fila de la BD.
type actual[F any] struct {
	id      uuid.UUID
	version int
	fila    F
}

type ventaActual struct {
	actual[ventaFila]
	productoID uuid.UUID
	legacyID   *int64
}

// estado: lo cargado en un tenant, por legacy_id.
type estado struct {
	maestros  map[string]map[int64]actual[maestroFila] // tabla → legacy → fila
	unidades  map[int64]actual[unidadFila]
	productos map[int64]actual[productoFila]
	ventas    []ventaActual // todas, también las creadas en la v2
}

func leerEstado(ctx context.Context, tx pgx.Tx) (estado, error) {
	st := estado{maestros: map[string]map[int64]actual[maestroFila]{}, unidades: map[int64]actual[unidadFila]{},
		productos: map[int64]actual[productoFila]{}}
	var legacy int64
	for _, t := range []tablaMaestro{tablaCategorias, tablaMarcas, tablaPresentaciones} {
		m := map[int64]actual[maestroFila]{}
		st.maestros[t.nombre] = m
		var a actual[maestroFila]
		rows, err := tx.Query(ctx, `SELECT legacy_id, id, version, nombre, activo FROM `+t.nombre+` WHERE legacy_id IS NOT NULL`)
		if err != nil {
			return st, err
		}
		if _, err := pgx.ForEachRow(rows, []any{&legacy, &a.id, &a.version, &a.fila.Nombre, &a.fila.Activo},
			func() error { m[legacy] = a; return nil }); err != nil {
			return st, err
		}
	}
	var u actual[unidadFila]
	rows, err := tx.Query(ctx, `SELECT legacy_id, id, version, nombre, abreviatura, codigo_sunat,
       coalesce(trim_scale(factor_sugerido)::text, ''), activo FROM unidades_medida WHERE legacy_id IS NOT NULL`)
	if err != nil {
		return st, err
	}
	if _, err := pgx.ForEachRow(rows, []any{&legacy, &u.id, &u.version, &u.fila.Nombre, &u.fila.Abreviatura, &u.fila.CodigoSunat,
		&u.fila.FactorSugerido, &u.fila.Activo}, func() error { st.unidades[legacy] = u; return nil }); err != nil {
		return st, err
	}
	var p actual[productoFila]
	rows, err = tx.Query(ctx, `SELECT legacy_id, id, version, codigo, nombre, coalesce(descripcion, ''), categoria_id::text,
       coalesce(marca_id::text, ''), coalesce(presentacion_id::text, ''), afectacion_igv, coalesce(isc_sistema, ''),
       coalesce(trim_scale(isc_tasa)::text, ''), coalesce(trim_scale(isc_monto)::text, ''), controla_lotes,
       coalesce(trim_scale(stock_minimo)::text, ''), coalesce(ubicacion, ''), activo
FROM productos WHERE legacy_id IS NOT NULL`)
	if err != nil {
		return st, err
	}
	f := &p.fila
	if _, err := pgx.ForEachRow(rows, []any{&legacy, &p.id, &p.version, &f.Codigo, &f.Nombre, &f.Descripcion, &f.CategoriaID,
		&f.MarcaID, &f.PresentacionID, &f.AfectacionIGV, &f.ISCSistema, &f.ISCTasa, &f.ISCMonto, &f.ControlaLotes,
		&f.StockMinimo, &f.Ubicacion, &f.Activo}, func() error { st.productos[legacy] = p; return nil }); err != nil {
		return st, err
	}
	rows, err = tx.Query(ctx, `SELECT id, version, producto_id, legacy_id, unidad_medida_id::text, trim_scale(factor)::text,
       es_base, coalesce(codigo_barras, ''), activo FROM producto_unidades ORDER BY id`)
	if err != nil {
		return st, err
	}
	st.ventas, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (ventaActual, error) {
		var v ventaActual
		return v, r.Scan(&v.id, &v.version, &v.productoID, &v.legacyID, &v.fila.UnidadMedidaID, &v.fila.Factor, &v.fila.EsBase,
			&v.fila.CodigoBarras, &v.fila.Activo)
	})
	return st, err
}

// Cambios: escrituras en la BD (0 en una reejecución sin cambios).
type Cambios struct {
	MaestrosCreados          int `json:"maestros_creados"`
	MaestrosActualizados     int `json:"maestros_actualizados"`
	UnidadesCreadas          int `json:"unidades_medida_creadas"`
	UnidadesActualizadas     int `json:"unidades_medida_actualizadas"`
	ProductosCreados         int `json:"productos_creados"`
	ProductosActualizados    int `json:"productos_actualizados"`
	UnidadesVentaCreadas     int `json:"unidades_venta_creadas"`
	UnidadesVentaModificadas int `json:"unidades_venta_modificadas"`
}

// Total de escrituras.
func (c Cambios) Total() int {
	return c.MaestrosCreados + c.MaestrosActualizados + c.UnidadesCreadas + c.UnidadesActualizadas + c.ProductosCreados +
		c.ProductosActualizados + c.UnidadesVentaCreadas + c.UnidadesVentaModificadas
}

func (c *Cambios) sumar(o Cambios) {
	c.MaestrosCreados += o.MaestrosCreados
	c.MaestrosActualizados += o.MaestrosActualizados
	c.UnidadesCreadas += o.UnidadesCreadas
	c.UnidadesActualizadas += o.UnidadesActualizadas
	c.ProductosCreados += o.ProductosCreados
	c.ProductosActualizados += o.ProductosActualizados
	c.UnidadesVentaCreadas += o.UnidadesVentaCreadas
	c.UnidadesVentaModificadas += o.UnidadesVentaModificadas
}

// CargaEmpresa: resultado de un tenant (legacy → id v2 por tabla).
type CargaEmpresa struct {
	Cambios          Cambios
	Categorias       map[int64]uuid.UUID
	Marcas           map[int64]uuid.UUID
	Presentaciones   map[int64]uuid.UUID
	Unidades         map[int64]uuid.UUID
	Productos        map[int64]uuid.UUID
	UnidadesVenta    map[int64]uuid.UUID // detalle_unidad_productos (almacén 0)
	SinReplicaDeOrg  bool                // sin fila en modulos_tenant
	unidadesCambiada map[string]bool     // unidad de medida (id) que cambió en los eventos Producto*
}

// CargarEmpresa aplica el plan de una empresa en una transacción del tenant
// (todo o nada). Idempotente: inserta lo que falta y devuelve lo que difiere
// a los valores del legado y del mapeo (R243); lo creado en la v2 no se toca,
// salvo dejar de ser la unidad base de un producto migrado.
func (d *Destino) CargarEmpresa(ctx context.Context, tid uuid.UUID, e EmpresaPlan) (CargaEmpresa, error) {
	var out CargaEmpresa
	err := datos.InTenantTx(tenant.With(ctx, tid), d.Pool, func(tx pgx.Tx) error {
		out = CargaEmpresa{Unidades: map[int64]uuid.UUID{}, Productos: map[int64]uuid.UUID{}, UnidadesVenta: map[int64]uuid.UUID{},
			unidadesCambiada: map[string]bool{}}
		// El mismo candado que los comandos de producto del servicio (design §5.1).
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('catalogo.productos:' || $1::text, 0))`, tid.String()); err != nil {
			return err
		}
		if err := tx.QueryRow(ctx, `SELECT NOT EXISTS (SELECT 1 FROM modulos_tenant)`).Scan(&out.SinReplicaDeOrg); err != nil {
			return err
		}
		hay, err := leerEstado(ctx, tx)
		if err != nil {
			return fmt.Errorf("leer el tenant: %w", err)
		}
		c := carga{d: d, tx: tx, tid: tid, hay: hay, out: &out}
		for _, m := range []struct {
			t    tablaMaestro
			plan []MaestroPlan
			ids  *map[int64]uuid.UUID
		}{
			{tablaCategorias, e.Categorias, &out.Categorias},
			{tablaMarcas, e.Marcas, &out.Marcas},
			{tablaPresentaciones, e.Presentaciones, &out.Presentaciones},
		} {
			if *m.ids, err = c.maestros(ctx, m.t, m.plan); err != nil {
				return fmt.Errorf("%s: %w", m.t.nombre, err)
			}
		}
		for _, u := range e.Unidades {
			if err := c.unidad(ctx, u); err != nil {
				return fmt.Errorf("unidad de medida %d: %w", u.LegacyID, err)
			}
		}
		for _, p := range e.Productos {
			if err := c.producto(ctx, p); err != nil {
				return fmt.Errorf("producto %d: %w", p.LegacyID, err)
			}
		}
		return c.otrosProductos(ctx)
	})
	return out, err
}

type carga struct {
	d   *Destino
	tx  pgx.Tx
	tid uuid.UUID
	hay estado
	out *CargaEmpresa
}

func (c *carga) auditar(ctx context.Context, entidad string, id uuid.UUID, antes, despues any) error {
	aid, err := c.d.id()
	if err != nil {
		return err
	}
	accion := accionModificar
	if antes == nil {
		accion = accionCrear
	}
	_, err = c.tx.Exec(ctx, `INSERT INTO auditoria_catalogo (id, tenant_id, actor, accion, entidad, entidad_id, antes, despues)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8)`, aid, c.tid, ActorMigracion, accion, entidad, id.String(), antes, despues)
	return err
}

// vista: lo que guarda la auditoría.
type vista[F any] struct {
	ID       uuid.UUID          `json:"id"`
	Version  int                `json:"version"`
	Datos    F                  `json:"datos"`
	Unidades []vista[ventaFila] `json:"unidades,omitempty"`
}

func (a actual[F]) vista() vista[F] { return vista[F]{ID: a.id, Version: a.version, Datos: a.fila} }

func (c *carga) maestros(ctx context.Context, t tablaMaestro, ms []MaestroPlan) (map[int64]uuid.UUID, error) {
	ids := map[int64]uuid.UUID{}
	for _, m := range ms {
		quiere := maestroFila{Nombre: m.Nombre, Activo: m.Activo}
		a, existe := c.hay.maestros[t.nombre][m.LegacyID]
		if existe && a.fila == quiere {
			ids[m.LegacyID] = a.id
			continue
		}
		n := actual[maestroFila]{id: a.id, version: a.version + 1, fila: quiere}
		var (
			antes any
			err   error
		)
		if existe {
			antes = a.vista()
			_, err = c.tx.Exec(ctx, `UPDATE `+t.nombre+` SET nombre = $2, activo = $3, version = $4, actualizado_en = now(),
       actualizado_por = $5 WHERE id = $1`, n.id, quiere.Nombre, quiere.Activo, n.version, ActorMigracion)
			c.out.Cambios.MaestrosActualizados++
		} else {
			if n.id, err = c.d.id(); err != nil {
				return nil, err
			}
			_, err = c.tx.Exec(ctx, `INSERT INTO `+t.nombre+` (id, tenant_id, nombre, activo, legacy_id, creado_por, actualizado_por)
VALUES ($1, $2, $3, $4, $5, $6, $6)`, n.id, c.tid, quiere.Nombre, quiere.Activo, m.LegacyID, ActorMigracion)
			c.out.Cambios.MaestrosCreados++
		}
		if err != nil {
			return nil, fmt.Errorf("%d: %w", m.LegacyID, err)
		}
		if err := c.auditar(ctx, t.entidad, n.id, antes, n.vista()); err != nil {
			return nil, err
		}
		ids[m.LegacyID] = n.id
	}
	return ids, nil
}

func (u UnidadPlan) fila() unidadFila {
	return unidadFila{Nombre: u.Nombre, Abreviatura: u.Abreviatura, CodigoSunat: u.CodigoSunat, FactorSugerido: u.FactorSugerido, Activo: u.Activo}
}

func (c *carga) unidad(ctx context.Context, u UnidadPlan) error {
	quiere := u.fila()
	a, existe := c.hay.unidades[u.LegacyID]
	if existe && a.fila == quiere {
		c.out.Unidades[u.LegacyID] = a.id
		return nil
	}
	n := actual[unidadFila]{id: a.id, version: a.version + 1, fila: quiere}
	var (
		antes any
		err   error
	)
	if existe {
		antes = a.vista()
		_, err = c.tx.Exec(ctx, `UPDATE unidades_medida SET nombre = $2, abreviatura = $3, codigo_sunat = $4,
       factor_sugerido = $5::text::numeric, activo = $6, version = $7, actualizado_en = now(), actualizado_por = $8 WHERE id = $1`,
			n.id, quiere.Nombre, quiere.Abreviatura, quiere.CodigoSunat, nulo(quiere.FactorSugerido), quiere.Activo, n.version, ActorMigracion)
		c.out.Cambios.UnidadesActualizadas++
		// Los eventos Producto* copian estos datos: sus productos suben de versión (R328).
		if a.fila.Nombre != quiere.Nombre || a.fila.Abreviatura != quiere.Abreviatura || a.fila.CodigoSunat != quiere.CodigoSunat {
			c.out.unidadesCambiada[n.id.String()] = true
		}
	} else {
		if n.id, err = c.d.id(); err != nil {
			return err
		}
		_, err = c.tx.Exec(ctx, `INSERT INTO unidades_medida (id, tenant_id, nombre, abreviatura, codigo_sunat, factor_sugerido,
       activo, legacy_id, creado_por, actualizado_por) VALUES ($1, $2, $3, $4, $5, $6::text::numeric, $7, $8, $9, $9)`,
			n.id, c.tid, quiere.Nombre, quiere.Abreviatura, quiere.CodigoSunat, nulo(quiere.FactorSugerido), quiere.Activo, u.LegacyID, ActorMigracion)
		c.out.Cambios.UnidadesCreadas++
	}
	if err != nil {
		return err
	}
	c.out.Unidades[u.LegacyID] = n.id
	return c.auditar(ctx, entidadUnidad, n.id, antes, n.vista())
}

// filas del producto con los ids v2 de sus maestros y unidades.
func (p ProductoPlan) fila(categorias, marcas, presentaciones map[int64]uuid.UUID) productoFila {
	f := productoFila{
		Codigo: p.Codigo, Nombre: p.Nombre, Descripcion: p.Descripcion, CategoriaID: categorias[p.CategoriaID].String(),
		AfectacionIGV: p.AfectacionIGV, ISCSistema: p.ISCSistema, ISCTasa: p.ISCTasa, ISCMonto: p.ISCMonto,
		ControlaLotes: p.ControlaLotes, StockMinimo: p.StockMinimo, Ubicacion: p.Ubicacion, Activo: p.Activo,
	}
	if p.MarcaID != nil {
		f.MarcaID = marcas[*p.MarcaID].String()
	}
	if p.PresentacionID != nil {
		f.PresentacionID = presentaciones[*p.PresentacionID].String()
	}
	return f
}

func (u UnidadVentaPlan) fila(unidades map[int64]uuid.UUID) ventaFila {
	return ventaFila{UnidadMedidaID: unidades[u.UnidadID].String(), Factor: u.Factor, EsBase: u.EsBase, CodigoBarras: u.CodigoBarras, Activo: u.Activo}
}

func (c *carga) producto(ctx context.Context, p ProductoPlan) error {
	quiere := p.fila(c.out.Categorias, c.out.Marcas, c.out.Presentaciones)
	a, existe := c.hay.productos[p.LegacyID]
	n := actual[productoFila]{id: a.id, version: a.version + 1, fila: quiere}
	if !existe {
		var err error
		if n.id, err = c.d.id(); err != nil {
			return err
		}
	}

	// Diferencia de las unidades de venta, por legacy_id.
	porLegacy := map[int64]ventaActual{}
	var antesVentas, otras []ventaActual
	usaCambiada := false
	for _, v := range c.hay.ventas {
		if existe && v.productoID == a.id {
			antesVentas = append(antesVentas, v)
			usaCambiada = usaCambiada || c.out.unidadesCambiada[v.fila.UnidadMedidaID]
			if v.legacyID == nil {
				otras = append(otras, v)
			}
		}
		if v.legacyID != nil {
			porLegacy[*v.legacyID] = v
		}
	}
	type cambio struct {
		n      ventaActual
		existe bool
	}
	var guardar []cambio
	despues := n.vista()
	for _, up := range p.Unidades {
		v, hay := porLegacy[up.LegacyID]
		f := up.fila(c.out.Unidades)
		if hay && v.fila == f && v.productoID == n.id {
			despues.Unidades = append(despues.Unidades, v.vista())
			c.out.UnidadesVenta[up.LegacyID] = v.id
			continue
		}
		nv := ventaActual{actual: actual[ventaFila]{id: v.id, version: v.version + 1, fila: f}, productoID: n.id, legacyID: &up.LegacyID}
		if !hay {
			var err error
			if nv.id, err = c.d.id(); err != nil {
				return err
			}
		}
		guardar = append(guardar, cambio{nv, hay})
		despues.Unidades = append(despues.Unidades, nv.vista())
		c.out.UnidadesVenta[up.LegacyID] = nv.id
	}
	c.out.Productos[p.LegacyID] = n.id
	// Una unidad creada en la v2 que pasó a ser la base deja de serlo.
	for i, v := range otras {
		if v.fila.EsBase {
			otras[i].fila.EsBase = false
			otras[i].version++
			c.out.Cambios.UnidadesVentaModificadas++
			usaCambiada = true
		}
		despues.Unidades = append(despues.Unidades, otras[i].vista())
	}
	if existe && a.fila == quiere && len(guardar) == 0 && !usaCambiada {
		return nil
	}

	if err := c.guardarProducto(ctx, p.LegacyID, n, existe); err != nil {
		return err
	}
	if len(guardar) > 0 || usaCambiada {
		// Suelta la base actual si cambia (una_base_por_producto no es diferible).
		if _, err := c.tx.Exec(ctx, `UPDATE producto_unidades SET es_base = false, version = version + 1
WHERE producto_id = $1 AND es_base AND legacy_id IS DISTINCT FROM $2`, n.id, p.Unidades[0].LegacyID); err != nil {
			return err
		}
	}
	for _, g := range guardar {
		if err := c.guardarVenta(ctx, g.n, g.existe); err != nil {
			return fmt.Errorf("unidad de venta %d: %w", *g.n.legacyID, err)
		}
	}
	var antes any
	if existe {
		va := a.vista()
		for _, v := range antesVentas {
			va.Unidades = append(va.Unidades, v.vista())
		}
		antes = va
	}
	return c.auditar(ctx, entidadProducto, n.id, antes, despues)
}

// otrosProductos: los que no son del plan (creados en la v2) y usan una unidad
// de medida que cambió también suben de versión (R328).
func (c *carga) otrosProductos(ctx context.Context) error {
	if len(c.out.unidadesCambiada) == 0 {
		return nil
	}
	var unidades, cargados []string
	for id := range c.out.unidadesCambiada {
		unidades = append(unidades, id)
	}
	for _, id := range c.out.Productos {
		cargados = append(cargados, id.String())
	}
	tag, err := c.tx.Exec(ctx, `UPDATE productos SET version = version + 1, actualizado_en = now(), actualizado_por = $3
WHERE id IN (SELECT producto_id FROM producto_unidades WHERE unidad_medida_id = ANY($1::text[]::uuid[]))
  AND NOT id = ANY(coalesce($2::text[]::uuid[], '{}'))`, unidades, cargados, ActorMigracion)
	c.out.Cambios.ProductosActualizados += int(tag.RowsAffected())
	return err
}

func (c *carga) guardarProducto(ctx context.Context, legacy int64, n actual[productoFila], existe bool) error {
	f := n.fila
	args := []any{n.id, f.Codigo, f.Nombre, nulo(f.Descripcion), f.CategoriaID, nulo(f.MarcaID), nulo(f.PresentacionID), f.AfectacionIGV,
		nulo(f.ISCSistema), nulo(f.ISCTasa), nulo(f.ISCMonto), f.ControlaLotes, nulo(f.StockMinimo), nulo(f.Ubicacion), f.Activo, ActorMigracion}
	if existe {
		c.out.Cambios.ProductosActualizados++
		// El legado no tiene sistema 03: sin NULL, el precio de la v2 violaría la restricción (P-CAT-12).
		_, err := c.tx.Exec(ctx, `UPDATE productos SET codigo = $2, nombre = $3, descripcion = $4, categoria_id = $5::text::uuid,
       marca_id = $6::text::uuid, presentacion_id = $7::text::uuid, afectacion_igv = $8, isc_sistema = $9,
       isc_tasa = $10::text::numeric, isc_monto = $11::text::numeric, isc_precio_sugerido = NULL, controla_lotes = $12,
       stock_minimo = $13::text::numeric, ubicacion = $14, activo = $15, actualizado_por = $16, actualizado_en = now(), version = $17
WHERE id = $1`, append(args, n.version)...)
		return err
	}
	c.out.Cambios.ProductosCreados++
	_, err := c.tx.Exec(ctx, `INSERT INTO productos (id, codigo, nombre, descripcion, categoria_id, marca_id, presentacion_id,
       afectacion_igv, isc_sistema, isc_tasa, isc_monto, controla_lotes, stock_minimo, ubicacion, activo, creado_por,
       actualizado_por, tenant_id, legacy_id)
VALUES ($1, $2, $3, $4, $5::text::uuid, $6::text::uuid, $7::text::uuid, $8, $9, $10::text::numeric, $11::text::numeric, $12,
       $13::text::numeric, $14, $15, $16, $16, $17, $18)`, append(args, c.tid, legacy)...)
	return err
}

func (c *carga) guardarVenta(ctx context.Context, v ventaActual, existe bool) error {
	f := v.fila
	args := []any{v.id, v.productoID, f.UnidadMedidaID, f.Factor, f.EsBase, nulo(f.CodigoBarras), f.Activo}
	if existe {
		c.out.Cambios.UnidadesVentaModificadas++
		_, err := c.tx.Exec(ctx, `UPDATE producto_unidades SET producto_id = $2, unidad_medida_id = $3::text::uuid,
       factor = $4::text::numeric, es_base = $5, codigo_barras = $6, activo = $7, version = version + 1 WHERE id = $1`, args...)
		return err
	}
	c.out.Cambios.UnidadesVentaCreadas++
	_, err := c.tx.Exec(ctx, `INSERT INTO producto_unidades (id, producto_id, unidad_medida_id, factor, es_base, codigo_barras,
       activo, tenant_id, legacy_id) VALUES ($1, $2, $3::text::uuid, $4::text::numeric, $5, $6, $7, $8, $9)`,
		append(args, c.tid, *v.legacyID)...)
	return err
}

func nulo(s string) any {
	if s == "" {
		return nil
	}
	return s
}
