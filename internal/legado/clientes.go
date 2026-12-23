package legado

import (
	"context"
	"database/sql"
	"fmt"
)

// ConsultaClientes: clientes → clientes (05-clientes T8, design §7). Mismas
// reglas que las demás consultas fijas (user_id se descarta).
const ConsultaClientes = `SELECT c.id, c.nombre, c.tipo_documento_id, c.documento, c.direccion, c.telefono, c.correo1, c.correo2,
       c.empresa_id, c.activo, c.borrado
FROM clientes c
ORDER BY c.id`

// ConsultasClientes: todas las del módulo (para la prueba sobre el texto).
var ConsultasClientes = map[string]string{
	"clientes":                 ConsultaClientes,
	"tipos_documento (03 T10)": ConsultaTiposDocumento,
	"empresas (02 T7)":         ConsultaEmpresas,
}

// Cliente legado.
type Cliente struct {
	ID              int64
	Nombre          string
	TipoDocumentoID *int64
	Documento       string
	Direccion       string
	Telefono        string
	Correos         [2]string // correo1, correo2
	EmpresaID       *int64
	Activo          *int
	Borrado         *int
}

// DatosClientes: lo que lee el módulo clientes.
type DatosClientes struct {
	Empresas       []Empresa
	TiposDocumento []TipoDocumento
	Clientes       []Cliente
}

// LeerClientes ejecuta las consultas fijas del módulo.
func LeerClientes(ctx context.Context, db Consultor) (DatosClientes, error) {
	var (
		d   DatosClientes
		err error
	)
	if d.Empresas, err = leerEmpresas(ctx, db); err != nil {
		return d, err
	}
	if err := consultar(ctx, db, ConsultaTiposDocumento, func(r *sql.Rows) error {
		t, err := escanearTipoDocumento(r)
		d.TiposDocumento = append(d.TiposDocumento, t)
		return err
	}); err != nil {
		return d, fmt.Errorf("legado: tipos_documento: %w", err)
	}
	if err := consultar(ctx, db, ConsultaClientes, func(r *sql.Rows) error {
		c, err := escanearCliente(r)
		d.Clientes = append(d.Clientes, c)
		return err
	}); err != nil {
		return d, fmt.Errorf("legado: clientes: %w", err)
	}
	return d, nil
}

func escanearCliente(r *sql.Rows) (Cliente, error) {
	var (
		c                                   Cliente
		nombre, doc, dir, tel, mail1, mail2 sql.NullString
		tipo, empresa, activo, borrado      sql.NullInt64
	)
	err := r.Scan(&c.ID, &nombre, &tipo, &doc, &dir, &tel, &mail1, &mail2, &empresa, &activo, &borrado)
	c.Nombre, c.Documento, c.Direccion, c.Telefono = recortar(nombre), recortar(doc), recortar(dir), recortar(tel)
	c.Correos = [2]string{recortar(mail1), recortar(mail2)}
	c.TipoDocumentoID, c.EmpresaID = int64Ptr(tipo), int64Ptr(empresa)
	c.Activo, c.Borrado = intPtr(activo), intPtr(borrado)
	return c, err
}
