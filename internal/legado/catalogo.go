package legado

import (
	"context"
	"database/sql"
	"fmt"
)

// Consultas fijas del módulo catalogo (04-catalogo T8, design §8). Mismas
// reglas que las demás: solo SELECT, columnas calificadas y listadas en
// Columnas. Los precios y costos los leen 06 y 07 (P-DAT-12, R360).
const (
	// ConsultaCategorias: tipo_productos → categorias.
	ConsultaCategorias = `SELECT c.id, c.tipo, c.empresa_id, c.activo, c.borrado
FROM tipo_productos c
ORDER BY c.id`

	// ConsultaMarcas: marcas → marcas.
	ConsultaMarcas = `SELECT m.id, m.nombre, m.empresa_id, m.activo, m.borrado
FROM marcas m
ORDER BY m.id`

	// ConsultaPresentaciones: presentacions → presentaciones.
	ConsultaPresentaciones = `SELECT p.id, p.presentacion, p.empresa_id, p.activo, p.borrado
FROM presentacions p
ORDER BY p.id`

	// ConsultaUnidades: unidads → unidades_medida.
	ConsultaUnidades = `SELECT u.id, u.nombre, u.abreviatura, u.cantidad, u.empresa_id, u.activo, u.borrado
FROM unidads u
ORDER BY u.id`

	// ConsultaProductos: productos (codigo_unidad se descarta: duplica el
	// código de la unidad base).
	ConsultaProductos = `SELECT p.id, p.empresa_id, p.codigo_producto, p.nombre, p.composicion, p.tipo_producto_id, p.marca_id,
       p.presentacion_id, p.afecto_igv, p.afecto_isc, p.tipo_tasa_isc, p.tasa_isc, p.activo_lotes, p.stock_minimo,
       p.ubicacion, p.activo, p.borrado
FROM productos p
ORDER BY p.id`

	// ConsultaDetallesUnidad: detalle_unidad_productos → producto_unidades.
	ConsultaDetallesUnidad = `SELECT d.id, d.producto_id, d.unidad_id, d.almacen_id, d.codigo_unidad, d.activo, d.borrado
FROM detalle_unidad_productos d
ORDER BY d.id`
)

// ConsultasCatalogo: todas las del módulo (para la prueba sobre el texto).
var ConsultasCatalogo = map[string]string{
	"categorias":       ConsultaCategorias,
	"marcas":           ConsultaMarcas,
	"presentaciones":   ConsultaPresentaciones,
	"unidades":         ConsultaUnidades,
	"productos":        ConsultaProductos,
	"detalles_unidad":  ConsultaDetallesUnidad,
	"empresas (02 T7)": ConsultaEmpresas,
}

// Maestro legado: categoría, marca o presentación.
type Maestro struct {
	ID        int64
	Nombre    string
	EmpresaID *int64
	Activo    *int
	Borrado   *int
}

// Unidad legado (unidads).
type Unidad struct {
	Maestro
	Abreviatura string
	Cantidad    *float64
}

// Producto legado (sin precios ni costos).
type Producto struct {
	ID             int64
	EmpresaID      *int64
	Codigo         string
	Nombre         string
	Composicion    string
	CategoriaID    *int64
	MarcaID        *int64
	PresentacionID *int64
	AfectoIGV      *int
	AfectoISC      *int
	TipoTasaISC    *int
	TasaISC        *float64
	ActivoLotes    *int
	StockMinimo    *float64
	Ubicacion      string
	Activo         *int
	Borrado        *int
}

// DetalleUnidad: fila de detalle_unidad_productos (almacen_id 0 = general).
type DetalleUnidad struct {
	ID         int64
	ProductoID *int64
	UnidadID   *int64
	AlmacenID  *int64
	Codigo     string
	Activo     *int
	Borrado    *int
}

// DatosCatalogo: lo que lee el módulo catalogo.
type DatosCatalogo struct {
	Empresas       []Empresa
	Categorias     []Maestro
	Marcas         []Maestro
	Presentaciones []Maestro
	Unidades       []Unidad
	Productos      []Producto
	Detalles       []DetalleUnidad
}

// LeerCatalogo ejecuta las consultas fijas del módulo.
func LeerCatalogo(ctx context.Context, db Consultor) (DatosCatalogo, error) {
	var (
		d   DatosCatalogo
		err error
	)
	if d.Empresas, err = leerEmpresas(ctx, db); err != nil {
		return d, err
	}
	maestros := func(dest *[]Maestro) func(*sql.Rows) error {
		return func(r *sql.Rows) error {
			m, err := escanearMaestro(r)
			*dest = append(*dest, m)
			return err
		}
	}
	pasos := []struct {
		nombre, q string
		fila      func(*sql.Rows) error
	}{
		{"categorias", ConsultaCategorias, maestros(&d.Categorias)},
		{"marcas", ConsultaMarcas, maestros(&d.Marcas)},
		{"presentaciones", ConsultaPresentaciones, maestros(&d.Presentaciones)},
		{"unidades", ConsultaUnidades, func(r *sql.Rows) error {
			var abreviatura sql.NullString
			var cantidad sql.NullFloat64
			m, err := escanearMaestro(r, &abreviatura, &cantidad)
			d.Unidades = append(d.Unidades, Unidad{Maestro: m, Abreviatura: recortar(abreviatura), Cantidad: float64Ptr(cantidad)})
			return err
		}},
		{"productos", ConsultaProductos, func(r *sql.Rows) error {
			p, err := escanearProducto(r)
			d.Productos = append(d.Productos, p)
			return err
		}},
		{"detalles_unidad", ConsultaDetallesUnidad, func(r *sql.Rows) error {
			var (
				x                         DetalleUnidad
				producto, unidad, almacen sql.NullInt64
				codigo                    sql.NullString
				activo, borrado           sql.NullInt64
			)
			err := r.Scan(&x.ID, &producto, &unidad, &almacen, &codigo, &activo, &borrado)
			x.ProductoID, x.UnidadID, x.AlmacenID = int64Ptr(producto), int64Ptr(unidad), int64Ptr(almacen)
			x.Codigo, x.Activo, x.Borrado = recortar(codigo), intPtr(activo), intPtr(borrado)
			d.Detalles = append(d.Detalles, x)
			return err
		}},
	}
	for _, p := range pasos {
		if err := consultar(ctx, db, p.q, p.fila); err != nil {
			return d, fmt.Errorf("legado: %s: %w", p.nombre, err)
		}
	}
	return d, nil
}

// escanearMaestro lee id, nombre, extras…, empresa, activo y borrado.
func escanearMaestro(r *sql.Rows, extras ...any) (Maestro, error) {
	var (
		m               Maestro
		nombre          sql.NullString
		empresa         sql.NullInt64
		activo, borrado sql.NullInt64
	)
	dest := append([]any{&m.ID, &nombre}, extras...)
	err := r.Scan(append(dest, &empresa, &activo, &borrado)...)
	m.Nombre, m.EmpresaID, m.Activo, m.Borrado = recortar(nombre), int64Ptr(empresa), intPtr(activo), intPtr(borrado)
	return m, err
}

func escanearProducto(r *sql.Rows) (Producto, error) {
	var (
		p                                      Producto
		empresa, categoria, marca, pres        sql.NullInt64
		codigo, nombre, composicion, ubicacion sql.NullString
		igv, isc, tipoISC, lotes, act, borrado sql.NullInt64
		tasaISC, stock                         sql.NullFloat64
	)
	err := r.Scan(&p.ID, &empresa, &codigo, &nombre, &composicion, &categoria, &marca, &pres, &igv, &isc, &tipoISC, &tasaISC,
		&lotes, &stock, &ubicacion, &act, &borrado)
	p.EmpresaID, p.CategoriaID, p.MarcaID, p.PresentacionID = int64Ptr(empresa), int64Ptr(categoria), int64Ptr(marca), int64Ptr(pres)
	p.Codigo, p.Nombre, p.Composicion, p.Ubicacion = recortar(codigo), recortar(nombre), recortar(composicion), recortar(ubicacion)
	p.AfectoIGV, p.AfectoISC, p.TipoTasaISC, p.TasaISC = intPtr(igv), intPtr(isc), intPtr(tipoISC), float64Ptr(tasaISC)
	p.ActivoLotes, p.StockMinimo = intPtr(lotes), float64Ptr(stock)
	p.Activo, p.Borrado = intPtr(act), intPtr(borrado)
	return p, err
}

func float64Ptr(n sql.NullFloat64) *float64 {
	if !n.Valid {
		return nil
	}
	v := n.Float64
	return &v
}
