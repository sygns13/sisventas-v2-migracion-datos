package legado

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"
)

// Consultas fijas del módulo organizacion (03-organizacion T10, design §8).
// Mismas reglas que las de identidad: solo SELECT, columnas calificadas y
// listadas en Columnas, sin credenciales.
const (
	// ConsultaEmpresasOrg: empresa completa (sin user_id, que se descarta).
	ConsultaEmpresasOrg = `SELECT e.id, e.ruc, e.razonsocial, e.nombre_comercial, e.direccion, e.telefono, e.email,
       e.activo, e.borrado, e.activo_cpe, e.ubigeo, e.distrito_id, e.created_at
FROM empresas e
ORDER BY e.id`

	// ConsultaAlmacenes: almacens → establecimientos.
	ConsultaAlmacenes = `SELECT a.id, a.nombre, a.direccion, a.empresa_id, a.activo, a.borrado, a.distrito_id, a.codigo
FROM almacens a
ORDER BY a.id`

	// ConsultaConfigs: configs (clave, valor, empresa; empresa_id = 0 = global).
	ConsultaConfigs = `SELECT c.id, c.valor, c.empresa_id, c.borrado
FROM configs c
ORDER BY c.empresa_id, c.id`

	// ConsultaPerfiles: datos_users → usuarios_empresa.
	ConsultaPerfiles = `SELECT d.id, d.user_id, d.empresa_id, d.nombres, d.apellido_paterno, d.apellido_materno, d.telefono,
       d.tipo_documento_id, d.documento, d.activo, d.borrado
FROM datos_users d
ORDER BY d.id`

	// ConsultaUsuariosAlmacen: users.almacen_id (0 = todos, P-DAT-11).
	ConsultaUsuariosAlmacen = `SELECT u.id, u.almacen_id
FROM users u
ORDER BY u.id`

	// ConsultaTiposDocumento: tipo_documentos (key = código SUNAT catálogo 06).
	ConsultaTiposDocumento = "SELECT t.id, t.`key`, t.borrado\nFROM tipo_documentos t\nORDER BY t.id"

	// ConsultaDistritos: nombre completo de cada distrito legado (R183: se
	// mapea a INEI por nombre, no por código).
	ConsultaDistritos = `SELECT di.id, di.nombre, pr.nombre, de.nombre
FROM distritos di
JOIN provincias pr ON pr.id = di.provincia_id
JOIN departamentos de ON de.id = pr.departamento_id
ORDER BY di.id`

	// ConsultaPrimeraVenta: fecha de la primera venta que se migra por
	// empresa (sin borradas ni INICIADO = 1, R19): vigente_desde del IGV.
	ConsultaPrimeraVenta = `SELECT v.empresa_id, MIN(v.fecha)
FROM ventas v
WHERE (v.borrado IS NULL OR v.borrado <> 1) AND v.estado <> 1
GROUP BY v.empresa_id
ORDER BY v.empresa_id`
)

// ConsultasOrganizacion: todas las del módulo (para la prueba sobre el texto).
var ConsultasOrganizacion = map[string]string{
	"empresas":         ConsultaEmpresasOrg,
	"almacenes":        ConsultaAlmacenes,
	"configs":          ConsultaConfigs,
	"perfiles":         ConsultaPerfiles,
	"usuarios_almacen": ConsultaUsuariosAlmacen,
	"tipos_documento":  ConsultaTiposDocumento,
	"distritos":        ConsultaDistritos,
	"primera_venta":    ConsultaPrimeraVenta,
	"usuarios (02 T7)": ConsultaUsuarios,
	"empresas (02 T7)": ConsultaEmpresas,
}

// EmpresaOrg: empresa legado con todo lo que usa organizacion.
type EmpresaOrg struct {
	ID              int64
	RUC             string
	RazonSocial     string
	NombreComercial string
	Direccion       string
	Telefono        string
	Email           string
	Activo          *int
	Borrado         *int
	ActivoCPE       *int
	Ubigeo          string // 5 caracteres en el legado (P-SUN-25): informativo
	DistritoID      *int64
	CreadoEn        *time.Time
}

// Almacen legado.
type Almacen struct {
	ID         int64
	Nombre     string
	Direccion  string
	EmpresaID  *int64
	Activo     *int
	Borrado    *int
	DistritoID *int64
	Codigo     string
}

// Config legado (clave por empresa; empresa 0 = global).
type Config struct {
	Clave     string
	Valor     string
	EmpresaID int64
	Borrado   *int
}

// Perfil: fila de datos_users.
type Perfil struct {
	ID              int64
	UserID          int64
	EmpresaID       *int64
	Nombres         string
	ApellidoPaterno string
	ApellidoMaterno string
	Telefono        string
	TipoDocumentoID *int64
	Documento       string
	Activo          *int
	Borrado         *int
}

// TipoDocumento legado.
type TipoDocumento struct {
	ID      int64
	Clave   string // key: código SUNAT catálogo 06
	Borrado *int
}

// Distrito legado con su provincia y departamento.
type Distrito struct {
	ID           int64
	Nombre       string
	Provincia    string
	Departamento string
}

// DatosOrganizacion: lo que lee el módulo organizacion (incluye lo de
// identidad, para reutilizar su plan de usuarios y roles).
type DatosOrganizacion struct {
	Identidad      Datos
	Empresas       []EmpresaOrg
	Almacenes      []Almacen
	Configs        []Config
	Perfiles       []Perfil
	AlmacenUsuario map[int64]*int64 // users.id → almacen_id (nil = NULL)
	TiposDocumento []TipoDocumento
	Distritos      map[int64]Distrito
	PrimeraVenta   map[int64]time.Time // empresa → fecha
}

// LeerOrganizacion ejecuta las consultas fijas del módulo.
func LeerOrganizacion(ctx context.Context, db Consultor) (DatosOrganizacion, error) {
	var (
		d   DatosOrganizacion
		err error
	)
	if d.Identidad, err = Leer(ctx, db); err != nil {
		return d, err
	}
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
		{"configs", ConsultaConfigs, func(r *sql.Rows) error {
			c, err := escanearConfig(r)
			d.Configs = append(d.Configs, c)
			return err
		}},
		{"perfiles", ConsultaPerfiles, func(r *sql.Rows) error {
			p, err := escanearPerfil(r)
			d.Perfiles = append(d.Perfiles, p)
			return err
		}},
		{"usuarios_almacen", ConsultaUsuariosAlmacen, func(r *sql.Rows) error {
			var (
				id  int64
				alm sql.NullInt64
			)
			err := r.Scan(&id, &alm)
			if d.AlmacenUsuario == nil {
				d.AlmacenUsuario = map[int64]*int64{}
			}
			d.AlmacenUsuario[id] = int64Ptr(alm)
			return err
		}},
		{"tipos_documento", ConsultaTiposDocumento, func(r *sql.Rows) error {
			t, err := escanearTipoDocumento(r)
			d.TiposDocumento = append(d.TiposDocumento, t)
			return err
		}},
		{"distritos", ConsultaDistritos, func(r *sql.Rows) error {
			var (
				x       Distrito
				n, p, e sql.NullString
			)
			err := r.Scan(&x.ID, &n, &p, &e)
			x.Nombre, x.Provincia, x.Departamento = n.String, p.String, e.String
			if d.Distritos == nil {
				d.Distritos = map[int64]Distrito{}
			}
			d.Distritos[x.ID] = x
			return err
		}},
		{"primera_venta", ConsultaPrimeraVenta, func(r *sql.Rows) error {
			var (
				emp   int64
				fecha sql.NullTime
			)
			err := r.Scan(&emp, &fecha)
			if d.PrimeraVenta == nil {
				d.PrimeraVenta = map[int64]time.Time{}
			}
			if fecha.Valid {
				d.PrimeraVenta[emp] = fecha.Time
			}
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

func consultar(ctx context.Context, db Consultor, q string, fila func(*sql.Rows) error) error {
	rows, err := db.QueryContext(ctx, q)
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		if err := fila(rows); err != nil {
			return err
		}
	}
	return rows.Err()
}

func escanearTipoDocumento(r *sql.Rows) (TipoDocumento, error) {
	var (
		t       TipoDocumento
		clave   sql.NullString
		borrado sql.NullInt64
	)
	err := r.Scan(&t.ID, &clave, &borrado)
	t.Clave, t.Borrado = recortar(clave), intPtr(borrado)
	return t, err
}

func escanearEmpresa(r *sql.Rows) (EmpresaOrg, error) {
	var (
		e                               EmpresaOrg
		ruc, rs, nc, dir, tel, mail, ub sql.NullString
		activo, borrado, cpe            sql.NullInt64
		distrito                        sql.NullInt64
		creado                          sql.NullTime
	)
	err := r.Scan(&e.ID, &ruc, &rs, &nc, &dir, &tel, &mail, &activo, &borrado, &cpe, &ub, &distrito, &creado)
	e.RUC, e.RazonSocial, e.NombreComercial = recortar(ruc), recortar(rs), recortar(nc)
	e.Direccion, e.Telefono, e.Email, e.Ubigeo = recortar(dir), recortar(tel), recortar(mail), recortar(ub)
	e.Activo, e.Borrado, e.ActivoCPE = intPtr(activo), intPtr(borrado), intPtr(cpe)
	e.DistritoID = int64Ptr(distrito)
	if creado.Valid {
		t := creado.Time
		e.CreadoEn = &t
	}
	return e, err
}

func escanearConfig(r *sql.Rows) (Config, error) {
	var (
		c       Config
		valor   sql.NullString
		borrado sql.NullInt64
	)
	err := r.Scan(&c.Clave, &valor, &c.EmpresaID, &borrado)
	c.Clave, c.Valor, c.Borrado = strings.TrimSpace(c.Clave), strings.TrimSpace(valor.String), intPtr(borrado)
	return c, err
}

func escanearAlmacen(r *sql.Rows) (Almacen, error) {
	var (
		a                   Almacen
		nombre, dir, codigo sql.NullString
		empresa, distrito   sql.NullInt64
		activo, borrado     sql.NullInt64
	)
	err := r.Scan(&a.ID, &nombre, &dir, &empresa, &activo, &borrado, &distrito, &codigo)
	a.Nombre, a.Direccion, a.Codigo = recortar(nombre), recortar(dir), recortar(codigo)
	a.EmpresaID, a.DistritoID = int64Ptr(empresa), int64Ptr(distrito)
	a.Activo, a.Borrado = intPtr(activo), intPtr(borrado)
	return a, err
}

func escanearPerfil(r *sql.Rows) (Perfil, error) {
	var (
		p                         Perfil
		nombres, ap, am, tel, doc sql.NullString
		empresa, tipo             sql.NullInt64
		activo, borrado           sql.NullInt64
	)
	err := r.Scan(&p.ID, &p.UserID, &empresa, &nombres, &ap, &am, &tel, &tipo, &doc, &activo, &borrado)
	p.Nombres, p.ApellidoPaterno, p.ApellidoMaterno = recortar(nombres), recortar(ap), recortar(am)
	p.Telefono, p.Documento = recortar(tel), recortar(doc)
	p.EmpresaID, p.TipoDocumentoID = int64Ptr(empresa), int64Ptr(tipo)
	p.Activo, p.Borrado = intPtr(activo), intPtr(borrado)
	return p, err
}

func recortar(s sql.NullString) string { return strings.TrimSpace(s.String) }
