package legado

import (
	"context"
	"database/sql"
	"fmt"
	"time"
)

// Consultas fijas del módulo inventario (07-inventario T9, design §8). Mismas
// reglas que las demás. Productos, unidades y detalles se leen con las de
// catalogo; aquí van el stock, los lotes, los movimientos manuales y los
// costos (P-DAT-12, R360). TIMESTAMP se lee en UTC (mysql-prueba).
const (
	// ConsultaStocks: stock por producto y almacén, en unidad base (sin UNIQUE).
	ConsultaStocks = `SELECT s.id, s.producto_id, s.almacen_id, s.cantidad, s.borrado
FROM stocks s
ORDER BY s.id`

	// ConsultaLotes: activo = 2 es el lote de una compra sin recibir (INV-08).
	ConsultaLotes = `SELECT l.id, l.producto_id, l.almacen_id, l.orden, l.nombre, l.fecha_ingreso, l.fecha_vencimiento,
       l.activo_vencimiento, l.cantidad, l.activo, l.borrado
FROM lotes l
ORDER BY l.id`

	// ConsultaRetiros: movimientos manuales (tipo 1 = ingreso, 0 = salida).
	ConsultaRetiros = `SELECT r.id, r.producto_id, r.almacen_id, r.lote_id, r.tipo, r.cantidad_real, r.user_id, r.motivo, r.fecha, r.hora,
       r.created_at, r.borrado
FROM retiro_entrada_productos r
ORDER BY r.id`

	// ConsultaCostosProducto: costo de la unidad base.
	ConsultaCostosProducto = `SELECT p.id, p.precio_compra
FROM productos p
ORDER BY p.id`

	// ConsultaCostosDetalle: costo por unidad y almacén (0 = general).
	ConsultaCostosDetalle = `SELECT d.id, d.costo_compra
FROM detalle_unidad_productos d
ORDER BY d.id`
)

// ConsultasInventario: todas las del módulo (para la prueba sobre el texto).
var ConsultasInventario = map[string]string{
	"stocks":                   ConsultaStocks,
	"lotes":                    ConsultaLotes,
	"retiros":                  ConsultaRetiros,
	"costos_producto":          ConsultaCostosProducto,
	"costos_detalle":           ConsultaCostosDetalle,
	"almacenes (03 T10)":       ConsultaAlmacenes,
	"configs (03 T10)":         ConsultaConfigs,
	"unidades (04 T8)":         ConsultaUnidades,
	"productos (04 T8)":        ConsultaProductos,
	"detalles_unidad (04 T8)":  ConsultaDetallesUnidad,
	"categorias (04 T8)":       ConsultaCategorias,
	"marcas (04 T8)":           ConsultaMarcas,
	"presentaciones (04 T8)":   ConsultaPresentaciones,
	"empresas mínimas (02 T7)": ConsultaEmpresas,
}

// Stock legado.
type Stock struct {
	ID         int64
	ProductoID *int64
	AlmacenID  *int64
	Cantidad   *float64
	Borrado    *int
}

// Lote legado.
type Lote struct {
	ID                int64
	ProductoID        *int64
	AlmacenID         *int64
	Orden             *int
	Nombre            string
	FechaIngreso      *time.Time
	FechaVencimiento  *time.Time
	ActivoVencimiento *int
	Cantidad          *float64
	Activo            *int
	Borrado           *int
}

// Retiro: fila de retiro_entrada_productos.
type Retiro struct {
	ID         int64
	ProductoID *int64
	AlmacenID  *int64
	LoteID     *int64 // 0 = sin lote
	Tipo       *int
	Cantidad   *float64
	UserID     *int64
	Motivo     string
	Fecha      *time.Time
	Hora       string // HH:MM:SS
	CreadoEn   *time.Time
	Borrado    *int
}

// DatosInventario: lo que lee el módulo inventario.
type DatosInventario struct {
	Catalogo      DatosCatalogo
	Almacenes     []Almacen
	Configs       []Config
	Stocks        []Stock
	Lotes         []Lote
	Retiros       []Retiro
	CostoProducto map[int64]*float64 // productos.id
	CostoDetalle  map[int64]*float64 // detalle_unidad_productos.id
}

// LeerInventario ejecuta las consultas fijas del módulo.
func LeerInventario(ctx context.Context, db Consultor) (DatosInventario, error) {
	d := DatosInventario{CostoProducto: map[int64]*float64{}, CostoDetalle: map[int64]*float64{}}
	var err error
	if d.Catalogo, err = LeerCatalogo(ctx, db); err != nil {
		return d, err
	}
	costo := func(dest map[int64]*float64) func(*sql.Rows) error {
		return func(r *sql.Rows) error {
			var (
				id int64
				v  sql.NullFloat64
			)
			err := r.Scan(&id, &v)
			dest[id] = float64Ptr(v)
			return err
		}
	}
	pasos := []struct {
		nombre, q string
		fila      func(*sql.Rows) error
	}{
		{"almacenes", ConsultaAlmacenes, func(r *sql.Rows) error {
			a, err := escanearAlmacen(r)
			d.Almacenes = append(d.Almacenes, a)
			return err
		}},
		{"configs", ConsultaConfigs, func(r *sql.Rows) error {
			c, err := escanearConfig(r)
			d.Configs = append(d.Configs, c)
			return err
		}},
		{"stocks", ConsultaStocks, func(r *sql.Rows) error {
			var (
				s                          Stock
				producto, almacen, borrado sql.NullInt64
				cantidad                   sql.NullFloat64
			)
			err := r.Scan(&s.ID, &producto, &almacen, &cantidad, &borrado)
			s.ProductoID, s.AlmacenID, s.Cantidad, s.Borrado = int64Ptr(producto), int64Ptr(almacen), float64Ptr(cantidad), intPtr(borrado)
			d.Stocks = append(d.Stocks, s)
			return err
		}},
		{"lotes", ConsultaLotes, func(r *sql.Rows) error {
			l, err := escanearLote(r)
			d.Lotes = append(d.Lotes, l)
			return err
		}},
		{"retiros", ConsultaRetiros, func(r *sql.Rows) error {
			x, err := escanearRetiro(r)
			d.Retiros = append(d.Retiros, x)
			return err
		}},
		{"costos_producto", ConsultaCostosProducto, costo(d.CostoProducto)},
		{"costos_detalle", ConsultaCostosDetalle, costo(d.CostoDetalle)},
	}
	for _, p := range pasos {
		if err := consultar(ctx, db, p.q, p.fila); err != nil {
			return d, fmt.Errorf("legado: %s: %w", p.nombre, err)
		}
	}
	return d, nil
}

func escanearLote(r *sql.Rows) (Lote, error) {
	var (
		l                                                 Lote
		producto, almacen, orden, activoV, activo, borrad sql.NullInt64
		nombre                                            sql.NullString
		ingreso, vence                                    sql.NullTime
		cantidad                                          sql.NullFloat64
	)
	err := r.Scan(&l.ID, &producto, &almacen, &orden, &nombre, &ingreso, &vence, &activoV, &cantidad, &activo, &borrad)
	l.ProductoID, l.AlmacenID, l.Orden, l.Nombre = int64Ptr(producto), int64Ptr(almacen), intPtr(orden), recortar(nombre)
	l.FechaIngreso, l.FechaVencimiento, l.ActivoVencimiento = timePtr(ingreso), timePtr(vence), intPtr(activoV)
	l.Cantidad, l.Activo, l.Borrado = float64Ptr(cantidad), intPtr(activo), intPtr(borrad)
	return l, err
}

func escanearRetiro(r *sql.Rows) (Retiro, error) {
	var (
		x                                              Retiro
		producto, almacen, lote, tipo, usuario, borrad sql.NullInt64
		motivo, hora                                   sql.NullString
		fecha, creado                                  sql.NullTime
		cantidad                                       sql.NullFloat64
	)
	err := r.Scan(&x.ID, &producto, &almacen, &lote, &tipo, &cantidad, &usuario, &motivo, &fecha, &hora, &creado, &borrad)
	x.ProductoID, x.AlmacenID, x.LoteID, x.Tipo = int64Ptr(producto), int64Ptr(almacen), int64Ptr(lote), intPtr(tipo)
	x.Cantidad, x.UserID, x.Motivo, x.Hora = float64Ptr(cantidad), int64Ptr(usuario), recortar(motivo), recortar(hora)
	x.Fecha, x.CreadoEn, x.Borrado = timePtr(fecha), timePtr(creado), intPtr(borrad)
	return x, err
}

func timePtr(n sql.NullTime) *time.Time {
	if !n.Valid {
		return nil
	}
	v := n.Time
	return &v
}
