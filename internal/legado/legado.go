// Package legado lee el MySQL del legado (sisventas2019) SOLO con SELECT
// (ADR-017 punto 1, R12). Las consultas son fijas y revisadas: nunca leen las
// columnas de credenciales (users.password, remember_token,
// verification_token; 02-identidad design §6.4). Una prueba lo verifica sobre
// el texto y la integración lo comprueba con un usuario MySQL que solo tiene
// SELECT sobre las columnas listadas aquí.
package legado

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
)

// ConsultaUsuarios: users + el primer perfil no borrado de datos_users (puede
// faltar: el legado tiene usuarios sin perfil, seguridad.md §8.6).
const ConsultaUsuarios = `SELECT u.id, u.name, u.email, u.tipo_user_id, u.empresa_id, u.activo, u.borrado,
       d.nombres, d.apellido_paterno, d.apellido_materno
FROM users u
LEFT JOIN datos_users d ON d.id = (
    SELECT MIN(d2.id) FROM datos_users d2
    WHERE d2.user_id = u.id AND (d2.borrado IS NULL OR d2.borrado <> 1))
ORDER BY u.id`

// ConsultaEmpresas: datos mínimos para la organización del IdP.
const ConsultaEmpresas = `SELECT e.id, e.ruc, e.razonsocial, e.nombre_comercial, e.activo, e.borrado
FROM empresas e
ORDER BY e.id`

// Columnas que la carga lee, por tabla. La integración crea un usuario MySQL
// con SELECT solo sobre ellas (GRANT por columna): si una consulta lee otra,
// MySQL la rechaza. Las de identidad (02 T7), organizacion (03 T10), catalogo
// (04 T8), clientes (05 T8), precios (06 T9) e inventario (07 T9).
var Columnas = map[string][]string{
	"users": {"id", "name", "email", "tipo_user_id", "empresa_id", "activo", "borrado", "almacen_id"},
	"datos_users": {"id", "user_id", "nombres", "apellido_paterno", "apellido_materno", "borrado",
		"empresa_id", "telefono", "tipo_documento_id", "documento", "activo"},
	"empresas": {"id", "ruc", "razonsocial", "nombre_comercial", "activo", "borrado",
		"direccion", "telefono", "email", "activo_cpe", "ubigeo", "distrito_id", "created_at"},
	"almacens":        {"id", "nombre", "direccion", "empresa_id", "activo", "borrado", "distrito_id", "codigo"},
	"configs":         {"id", "valor", "empresa_id", "borrado"},
	"tipo_documentos": {"id", "key", "borrado"},
	"departamentos":   {"id", "nombre"},
	"provincias":      {"id", "nombre", "departamento_id"},
	"distritos":       {"id", "nombre", "provincia_id"},
	"ventas": {"id", "empresa_id", "fecha", "estado", "borrado", "almacen_id", "subtotal_inafecto", "subtotal_exonerado",
		"subtotal_afecto", "igv", "isc", "total_monto", "cantidad_icbper", "monto_icbper"},
	"detalle_ventas": {"id", "venta_id", "producto_id", "unidad", "cantidad", "cantidad_real", "precio_venta", "descuento",
		"tipo_descuento", "precio_total", "borrado"},
	"tipo_productos": {"id", "tipo", "empresa_id", "activo", "borrado"},
	"marcas":         {"id", "nombre", "empresa_id", "activo", "borrado"},
	"presentacions":  {"id", "presentacion", "empresa_id", "activo", "borrado"},
	"unidads":        {"id", "nombre", "cantidad", "abreviatura", "empresa_id", "activo", "borrado"},
	"productos": {"id", "empresa_id", "codigo_producto", "nombre", "composicion", "tipo_producto_id", "marca_id",
		"presentacion_id", "afecto_igv", "afecto_isc", "tipo_tasa_isc", "tasa_isc", "activo_lotes", "stock_minimo",
		"ubicacion", "activo", "borrado", "precio_unidad", "precio_compra"},
	"detalle_unidad_productos": {"id", "producto_id", "unidad_id", "almacen_id", "codigo_unidad", "activo", "borrado", "precio", "costo_compra"},
	"stocks":                   {"id", "producto_id", "almacen_id", "cantidad", "borrado"},
	"lotes": {"id", "producto_id", "almacen_id", "orden", "nombre", "fecha_ingreso", "fecha_vencimiento", "activo_vencimiento",
		"cantidad", "activo", "borrado"},
	"retiro_entrada_productos": {"id", "producto_id", "almacen_id", "lote_id", "tipo", "cantidad_real", "user_id", "motivo",
		"fecha", "hora", "created_at", "borrado"},
	"clientes": {"id", "nombre", "tipo_documento_id", "documento", "direccion", "telefono", "correo1", "correo2",
		"empresa_id", "activo", "borrado"},
}

// ColumnasProhibidas: credenciales del legado (RETIRAR, design §7).
var ColumnasProhibidas = []string{"password", "remember_token", "verification_token"}

// Usuario legado (sin credenciales).
type Usuario struct {
	ID              int64
	Nombre          string // users.name: el login del legado (informativo en la v2)
	Email           string
	TipoUserID      int
	EmpresaID       *int64
	Activo          *int
	Borrado         *int
	TienePerfil     bool // hay fila en datos_users
	Nombres         string
	ApellidoPaterno string
	ApellidoMaterno string
}

// Empresa legado.
type Empresa struct {
	ID              int64
	RUC             string
	RazonSocial     string
	NombreComercial string
	Activo          *int
	Borrado         *int
}

// Datos leídos del legado.
type Datos struct {
	Usuarios []Usuario
	Empresas []Empresa
}

// Consultor es lo mínimo de *sql.DB que usa Leer.
type Consultor interface {
	QueryContext(ctx context.Context, q string, args ...any) (*sql.Rows, error)
}

// Leer ejecuta las dos consultas fijas. ctx lleva el deadline de la carga.
func Leer(ctx context.Context, db Consultor) (Datos, error) {
	var d Datos
	us, err := leerUsuarios(ctx, db)
	if err != nil {
		return d, err
	}
	es, err := leerEmpresas(ctx, db)
	if err != nil {
		return d, err
	}
	d.Usuarios, d.Empresas = us, es
	return d, nil
}

func leerUsuarios(ctx context.Context, db Consultor) ([]Usuario, error) {
	rows, err := db.QueryContext(ctx, ConsultaUsuarios)
	if err != nil {
		return nil, fmt.Errorf("legado: usuarios: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []Usuario
	for rows.Next() {
		var (
			u               Usuario
			nombre, email   sql.NullString
			empresa         sql.NullInt64
			activo, borrado sql.NullInt64
			nombres, ap, am sql.NullString
		)
		if err := rows.Scan(&u.ID, &nombre, &email, &u.TipoUserID, &empresa, &activo, &borrado, &nombres, &ap, &am); err != nil {
			return nil, fmt.Errorf("legado: usuarios: %w", err)
		}
		u.Nombre = strings.TrimSpace(nombre.String)
		u.Email = strings.TrimSpace(email.String)
		u.EmpresaID = int64Ptr(empresa)
		u.Activo, u.Borrado = intPtr(activo), intPtr(borrado)
		u.TienePerfil = nombres.Valid || ap.Valid || am.Valid
		u.Nombres = strings.TrimSpace(nombres.String)
		u.ApellidoPaterno = strings.TrimSpace(ap.String)
		u.ApellidoMaterno = strings.TrimSpace(am.String)
		out = append(out, u)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("legado: usuarios: %w", err)
	}
	return out, nil
}

func leerEmpresas(ctx context.Context, db Consultor) ([]Empresa, error) {
	rows, err := db.QueryContext(ctx, ConsultaEmpresas)
	if err != nil {
		return nil, fmt.Errorf("legado: empresas: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []Empresa
	for rows.Next() {
		var (
			e               Empresa
			ruc, rs, nc     sql.NullString
			activo, borrado sql.NullInt64
		)
		if err := rows.Scan(&e.ID, &ruc, &rs, &nc, &activo, &borrado); err != nil {
			return nil, fmt.Errorf("legado: empresas: %w", err)
		}
		e.RUC = strings.TrimSpace(ruc.String)
		e.RazonSocial = strings.TrimSpace(rs.String)
		e.NombreComercial = strings.TrimSpace(nc.String)
		e.Activo, e.Borrado = intPtr(activo), intPtr(borrado)
		out = append(out, e)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("legado: empresas: %w", err)
	}
	return out, nil
}

func int64Ptr(n sql.NullInt64) *int64 {
	if !n.Valid {
		return nil
	}
	v := n.Int64
	return &v
}

func intPtr(n sql.NullInt64) *int {
	if !n.Valid {
		return nil
	}
	v := int(n.Int64)
	return &v
}
