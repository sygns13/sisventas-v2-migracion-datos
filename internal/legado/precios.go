package legado

import (
	"context"
	"database/sql"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"
)

// Consultas fijas del módulo precios (06-precios-promociones T9, design §8).
// Mismas reglas que las demás. Productos, unidades y detalles se leen con las
// de catalogo; aquí solo van sus precios (con IGV; los costos son de 07).
const (
	// ConsultaPreciosProducto: precio de la unidad base.
	ConsultaPreciosProducto = `SELECT p.id, p.precio_unidad
FROM productos p
ORDER BY p.id`

	// ConsultaPreciosDetalle: precio por unidad y almacén (0 = general).
	ConsultaPreciosDetalle = `SELECT d.id, d.precio
FROM detalle_unidad_productos d
ORDER BY d.id`

	// ConsultaVentasEmitidas: ventas facturadas (2, 3 y 4; sin INICIADO ni
	// anuladas), para la muestra que se vuelve a cotizar.
	ConsultaVentasEmitidas = `SELECT v.id, v.empresa_id, v.fecha, v.almacen_id, v.subtotal_inafecto, v.subtotal_exonerado, v.subtotal_afecto,
       v.igv, v.isc, v.total_monto, v.cantidad_icbper, v.monto_icbper
FROM ventas v
WHERE v.estado IN (2, 3, 4) AND (v.borrado IS NULL OR v.borrado <> 1)
ORDER BY v.id`

	// ConsultaLineasEmitidas: líneas de esas ventas.
	ConsultaLineasEmitidas = `SELECT l.id, l.venta_id, l.producto_id, l.unidad, l.cantidad, l.cantidad_real, l.precio_venta, l.descuento,
       l.tipo_descuento, l.precio_total
FROM detalle_ventas l
JOIN ventas v ON v.id = l.venta_id
WHERE v.estado IN (2, 3, 4) AND (v.borrado IS NULL OR v.borrado <> 1) AND (l.borrado IS NULL OR l.borrado <> 1)
ORDER BY l.id`
)

// ConsultasPrecios: todas las del módulo (para la prueba sobre el texto).
var ConsultasPrecios = map[string]string{
	"precios_producto":         ConsultaPreciosProducto,
	"precios_detalle":          ConsultaPreciosDetalle,
	"ventas_emitidas":          ConsultaVentasEmitidas,
	"lineas_emitidas":          ConsultaLineasEmitidas,
	"empresas (03 T10)":        ConsultaEmpresasOrg,
	"almacenes (03 T10)":       ConsultaAlmacenes,
	"primera_venta (03 T10)":   ConsultaPrimeraVenta,
	"unidades (04 T8)":         ConsultaUnidades,
	"productos (04 T8)":        ConsultaProductos,
	"detalles_unidad (04 T8)":  ConsultaDetallesUnidad,
	"categorias (04 T8)":       ConsultaCategorias,
	"marcas (04 T8)":           ConsultaMarcas,
	"presentaciones (04 T8)":   ConsultaPresentaciones,
	"empresas mínimas (02 T7)": ConsultaEmpresas,
}

// Tipos de descuento de detalle_ventas (Constantes.java).
const (
	DescuentoPorcentaje = 1
	DescuentoFijo       = 2
)

// Venta emitida del legado, con sus líneas.
type Venta struct {
	ID        int64
	EmpresaID int64
	Fecha     time.Time
	AlmacenID int64
	Inafecto  float64
	Exonerado float64
	Afecto    float64
	IGV       float64
	ISC       float64
	Total     float64
	ICBPER    float64 // cantidad × monto: el legado lo cobra por venta
	Lineas    []LineaVenta
}

// LineaVenta de una venta emitida.
type LineaVenta struct {
	ID            int64
	ProductoID    int64
	Unidad        string
	Cantidad      float64 // en la unidad de venta
	Factor        float64 // cantidad_real: unidades base que contiene
	Precio        float64
	Descuento     float64
	TipoDescuento int
	Total         float64
}

// DatosPrecios: lo que lee el módulo precios.
type DatosPrecios struct {
	Catalogo       DatosCatalogo
	Empresas       []EmpresaOrg
	Almacenes      []Almacen
	PrimeraVenta   map[int64]time.Time
	PrecioProducto map[int64]*float64 // productos.id
	PrecioDetalle  map[int64]*float64 // detalle_unidad_productos.id
	Ventas         []Venta
}

// LeerPrecios ejecuta las consultas fijas del módulo.
func LeerPrecios(ctx context.Context, db Consultor) (DatosPrecios, error) {
	d := DatosPrecios{PrimeraVenta: map[int64]time.Time{}, PrecioProducto: map[int64]*float64{}, PrecioDetalle: map[int64]*float64{}}
	var err error
	if d.Catalogo, err = LeerCatalogo(ctx, db); err != nil {
		return d, err
	}
	precio := func(dest map[int64]*float64) func(*sql.Rows) error {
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
	indice := map[int64]int{}
	pasos := []struct {
		nombre, q string
		fila      func(*sql.Rows) error
	}{
		{"empresas", ConsultaEmpresasOrg, func(r *sql.Rows) error {
			e, err := escanearEmpresa(r)
			d.Empresas = append(d.Empresas, e)
			return err
		}},
		{"almacenes", ConsultaAlmacenes, func(r *sql.Rows) error {
			a, err := escanearAlmacen(r)
			d.Almacenes = append(d.Almacenes, a)
			return err
		}},
		{"primera_venta", ConsultaPrimeraVenta, func(r *sql.Rows) error {
			var (
				empresa int64
				fecha   sql.NullTime
			)
			err := r.Scan(&empresa, &fecha)
			if fecha.Valid {
				d.PrimeraVenta[empresa] = fecha.Time
			}
			return err
		}},
		{"precios_producto", ConsultaPreciosProducto, precio(d.PrecioProducto)},
		{"precios_detalle", ConsultaPreciosDetalle, precio(d.PrecioDetalle)},
		{"ventas_emitidas", ConsultaVentasEmitidas, func(r *sql.Rows) error {
			v, err := escanearVenta(r)
			indice[v.ID] = len(d.Ventas)
			d.Ventas = append(d.Ventas, v)
			return err
		}},
		{"lineas_emitidas", ConsultaLineasEmitidas, func(r *sql.Rows) error {
			var (
				l      LineaVenta
				venta  int64
				unidad sql.NullString
				tipo   sql.NullInt64
			)
			if err := r.Scan(&l.ID, &venta, &l.ProductoID, &unidad, &l.Cantidad, &l.Factor, &l.Precio, &l.Descuento, &tipo, &l.Total); err != nil {
				return err
			}
			l.Unidad, l.TipoDescuento = recortar(unidad), int(tipo.Int64)
			if i, ok := indice[venta]; ok {
				d.Ventas[i].Lineas = append(d.Ventas[i].Lineas, l)
			}
			return nil
		}},
	}
	for _, p := range pasos {
		if err := consultar(ctx, db, p.q, p.fila); err != nil {
			return d, fmt.Errorf("legado: %s: %w", p.nombre, err)
		}
	}
	return d, nil
}

func escanearVenta(r *sql.Rows) (Venta, error) {
	var (
		v               Venta
		cantidad, monto sql.NullFloat64
	)
	err := r.Scan(&v.ID, &v.EmpresaID, &v.Fecha, &v.AlmacenID, &v.Inafecto, &v.Exonerado, &v.Afecto, &v.IGV, &v.ISC, &v.Total, &cantidad, &monto)
	v.ICBPER = cantidad.Float64 * monto.Float64
	return v, err
}

// Orígenes de InicioVigencia.
const (
	OrigenPrimeraVenta = "primera venta migrada"
	OrigenCreacion     = "creación de la empresa (sin ventas)"
	OrigenCorrida      = "fecha de la corrida (sin ventas ni fecha de creación)"
)

// InicioVigencia: desde cuándo rigen la tasa de IGV y las listas de precios
// migradas de una empresa (R244, R493), y de dónde sale la fecha.
func InicioVigencia(primeraVenta map[int64]time.Time, empresa int64, creada *time.Time, hoy time.Time) (time.Time, string) {
	f, origen := hoy, OrigenCorrida
	if v, ok := primeraVenta[empresa]; ok {
		f, origen = v, OrigenPrimeraVenta
	} else if creada != nil {
		f, origen = *creada, OrigenCreacion
	}
	return time.Date(f.Year(), f.Month(), f.Day(), 0, 0, 0, 0, time.UTC), origen
}

// Decimal: double del legado → numeric(18,6) en su forma canónica ("0.5").
// "" si es NULL, negativo o no cabe; exacto = false si se perdió algo.
func Decimal(f *float64) (s string, exacto bool) {
	if f == nil {
		return "", true
	}
	if math.IsNaN(*f) || *f < 0 || *f >= 1e12 {
		return "", false
	}
	s = strconv.FormatFloat(*f, 'f', 6, 64)
	s = strings.TrimSuffix(strings.TrimRight(s, "0"), ".")
	v, err := strconv.ParseFloat(s, 64)
	return s, err == nil && v == *f
}
