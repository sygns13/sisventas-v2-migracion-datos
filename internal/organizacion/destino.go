package organizacion

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sygns13/sisventas-v2-libs-go/datos"
	"github.com/sygns13/sisventas-v2-libs-go/tenant"
)

// Auditoría de la carga (ORG-R8): mismas acciones y entidades que el servicio
// (organizacion/internal/aplicacion/vistas.go), con actor svc-migracion.
const (
	ActorMigracion      = "svc-migracion"
	accionCrear         = "CREAR"
	accionModificar     = "MODIFICAR"
	entidadEmpresa      = "empresa"
	entidadEstablecim   = "establecimiento"
	entidadTasa         = "tasa_impuesto"
	entidadModulos      = "modulos"
	entidadPreferencias = "preferencias"
	entidadUsuario      = "usuario"
	TipoSnapshot        = "pe.sisventas.organizacion.OrganizacionSnapshot.v1"
	maxCorrelativoSUNAT = 9999
)

// Destino: la BD de Organización con el rol de la app (<svc>_app, sin
// BYPASSRLS): cada tenant se carga en su transacción con app.tenant_id
// fijado (ADR-017 punto 3, ADR-005).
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

// Catalogo lee el ubigeo INEI y el catálogo SUNAT 06 de la BD destino (los
// mismos contra los que validan las FK).
func (d *Destino) Catalogo(ctx context.Context) (Catalogo, error) {
	var ds []DistritoINEI
	rows, err := d.Pool.Query(ctx, `SELECT di.ubigeo, di.nombre, pr.nombre, de.nombre
FROM distritos di JOIN provincias pr ON pr.codigo = di.provincia JOIN departamentos de ON de.codigo = pr.departamento`)
	if err != nil {
		return Catalogo{}, fmt.Errorf("catálogo de ubigeo: %w", err)
	}
	for rows.Next() {
		var x DistritoINEI
		if err := rows.Scan(&x.Ubigeo, &x.Distrito, &x.Provincia, &x.Departamento); err != nil {
			rows.Close()
			return Catalogo{}, err
		}
		ds = append(ds, x)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return Catalogo{}, err
	}
	var ts []TipoDocumento
	rows, err = d.Pool.Query(ctx, `SELECT codigo, longitud_min, longitud_max, solo_digitos FROM tipos_documento_identidad WHERE activo`)
	if err != nil {
		return Catalogo{}, fmt.Errorf("catálogo SUNAT 06: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var (
			t        TipoDocumento
			min, max *int16
		)
		if err := rows.Scan(&t.Codigo, &min, &max, &t.SoloDigitos); err != nil {
			return Catalogo{}, err
		}
		t.LongitudMin, t.LongitudMax = intDe(min), intDe(max)
		ts = append(ts, t)
	}
	if err := rows.Err(); err != nil {
		return Catalogo{}, err
	}
	if len(ds) == 0 {
		return Catalogo{}, errors.New("catálogo de ubigeo vacío: ¿la BD de organizacion está migrada?")
	}
	return NuevoCatalogo(ds, ts), nil
}

func intDe(v *int16) *int {
	if v == nil {
		return nil
	}
	n := int(*v)
	return &n
}

// Tenant destino: tenant_id (alias de la organización) e id de la
// organización en el IdP.
type Tenant struct {
	ID    uuid.UUID
	KCOrg string
}

// Cambios: escrituras en la BD (0 en una reejecución sin cambios).
type Cambios struct {
	EmpresasCreadas              int `json:"empresas_creadas"`
	EmpresasActualizadas         int `json:"empresas_actualizadas"`
	EstablecimientosCreados      int `json:"establecimientos_creados"`
	EstablecimientosActualizados int `json:"establecimientos_actualizados"`
	TasasCreadas                 int `json:"tasas_creadas"`
	ModulosCreados               int `json:"modulos_creados"`
	ModulosActualizados          int `json:"modulos_actualizados"`
	PreferenciasCreadas          int `json:"preferencias_creadas"`
	PreferenciasActualizadas     int `json:"preferencias_actualizadas"`
	UsuariosCreados              int `json:"usuarios_creados"`
	UsuariosActualizados         int `json:"usuarios_actualizados"`
	AsignacionesAgregadas        int `json:"asignaciones_agregadas"`
	AsignacionesQuitadas         int `json:"asignaciones_quitadas"`
}

// Total de escrituras.
func (c Cambios) Total() int {
	return c.EmpresasCreadas + c.EmpresasActualizadas + c.EstablecimientosCreados + c.EstablecimientosActualizados +
		c.TasasCreadas + c.ModulosCreados + c.ModulosActualizados + c.PreferenciasCreadas + c.PreferenciasActualizadas +
		c.UsuariosCreados + c.UsuariosActualizados + c.AsignacionesAgregadas + c.AsignacionesQuitadas
}

func (c *Cambios) sumar(o Cambios) {
	c.EmpresasCreadas += o.EmpresasCreadas
	c.EmpresasActualizadas += o.EmpresasActualizadas
	c.EstablecimientosCreados += o.EstablecimientosCreados
	c.EstablecimientosActualizados += o.EstablecimientosActualizados
	c.TasasCreadas += o.TasasCreadas
	c.ModulosCreados += o.ModulosCreados
	c.ModulosActualizados += o.ModulosActualizados
	c.PreferenciasCreadas += o.PreferenciasCreadas
	c.PreferenciasActualizadas += o.PreferenciasActualizadas
	c.UsuariosCreados += o.UsuariosCreados
	c.UsuariosActualizados += o.UsuariosActualizados
	c.AsignacionesAgregadas += o.AsignacionesAgregadas
	c.AsignacionesQuitadas += o.AsignacionesQuitadas
}

// CargaEmpresa: resultado de un tenant.
type CargaEmpresa struct {
	Cambios          Cambios
	Establecimientos map[int64]uuid.UUID // legacy almacén → id
	Avisos           []Aviso
}

// CargarEmpresa aplica el plan de una empresa en una transacción del tenant
// (todo o nada). subs: legacy_user_id canónico → sub del IdP; un usuario sin
// sub no se carga (lo informa el llamador). Idempotente: inserta lo que
// falta y actualiza lo que difiere del legado, salvo el codigo_sunat de un
// establecimiento ya cargado (editable, R174) y las tasas (inmutables una vez
// vigentes, H-ORG-04: solo se crea la IGV si el tenant no tiene ninguna).
func (d *Destino) CargarEmpresa(ctx context.Context, t Tenant, e EmpresaPlan, subs map[int64]string) (CargaEmpresa, error) {
	var out CargaEmpresa
	err := datos.InTenantTx(tenant.With(ctx, t.ID), d.Pool, func(tx pgx.Tx) error {
		out = CargaEmpresa{Establecimientos: map[int64]uuid.UUID{}}
		c := carga{d: d, tx: tx, t: t, out: &out}
		if err := c.empresa(ctx, e); err != nil {
			return fmt.Errorf("empresa: %w", pistaOtroTenant(err))
		}
		if err := c.establecimientos(ctx, e); err != nil {
			return fmt.Errorf("establecimientos: %w", err)
		}
		if err := c.tasa(ctx, e.Tasa); err != nil {
			return fmt.Errorf("tasa IGV: %w", err)
		}
		if err := c.modulos(ctx, e.Modulos); err != nil {
			return fmt.Errorf("módulos: %w", err)
		}
		if err := c.preferencias(ctx, e.Preferencias); err != nil {
			return fmt.Errorf("preferencias: %w", err)
		}
		if err := c.usuarios(ctx, e.Usuarios, subs); err != nil {
			return fmt.Errorf("usuarios: %w", err)
		}
		return nil
	})
	return out, err
}

type carga struct {
	d   *Destino
	tx  pgx.Tx
	t   Tenant
	out *CargaEmpresa
}

func (c *carga) auditar(ctx context.Context, accion, entidad, entidadID string, antes, despues any) error {
	id, err := c.d.id()
	if err != nil {
		return err
	}
	_, err = c.tx.Exec(ctx, `INSERT INTO auditoria_configuracion (id, tenant_id, actor, accion, entidad, entidad_id, antes, despues)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8)`, id, c.t.ID, ActorMigracion, accion, entidad, entidadID, antes, despues)
	return err
}

// empresaFila: columnas comparables de empresas ("" = NULL en los opcionales).
type empresaFila struct {
	RUC             string `json:"ruc"`
	RazonSocial     string `json:"razonSocial"`
	NombreComercial string `json:"nombreComercial,omitempty"`
	DireccionFiscal string `json:"direccionFiscal"`
	Ubigeo          string `json:"ubigeo"`
	Telefono        string `json:"telefono,omitempty"`
	Email           string `json:"email,omitempty"`
	Estado          string `json:"estado"`
	KCOrg           string `json:"kcOrgId"`
	LegacyID        int64  `json:"legacyId"`
}

func (c *carga) empresa(ctx context.Context, e EmpresaPlan) error {
	quiere := empresaFila{
		RUC: e.RUC, RazonSocial: e.RazonSocial, NombreComercial: deref(e.NombreComercial), DireccionFiscal: e.DireccionFiscal,
		Ubigeo: e.Ubigeo, Telefono: deref(e.Telefono), Email: deref(e.Email), Estado: e.Estado, KCOrg: c.t.KCOrg, LegacyID: e.LegacyID,
	}
	var (
		hay              empresaFila
		nc, tel, mail, k *string
		legacy           *int64
	)
	err := c.tx.QueryRow(ctx, `SELECT ruc, razon_social, nombre_comercial, direccion_fiscal, ubigeo, telefono, email::text,
       estado, kc_org_id, legacy_id FROM empresas WHERE id = $1`, c.t.ID).
		Scan(&hay.RUC, &hay.RazonSocial, &nc, &hay.DireccionFiscal, &hay.Ubigeo, &tel, &mail, &hay.Estado, &k, &legacy)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		if _, err := c.tx.Exec(ctx, `INSERT INTO empresas (id, ruc, razon_social, nombre_comercial, direccion_fiscal, ubigeo,
       telefono, email, estado, kc_org_id, legacy_id, creado_por, actualizado_por)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8::text, $9, $10, $11, $12, $12)`,
			c.t.ID, quiere.RUC, quiere.RazonSocial, nulo(quiere.NombreComercial), quiere.DireccionFiscal, quiere.Ubigeo,
			nulo(quiere.Telefono), nulo(quiere.Email), quiere.Estado, quiere.KCOrg, quiere.LegacyID, ActorMigracion); err != nil {
			return err
		}
		c.out.Cambios.EmpresasCreadas++
		return c.auditar(ctx, accionCrear, entidadEmpresa, c.t.ID.String(), nil, quiere)
	case err != nil:
		return err
	}
	hay.NombreComercial, hay.Telefono, hay.Email, hay.KCOrg = deref(nc), deref(tel), deref(mail), deref(k)
	if legacy != nil {
		hay.LegacyID = *legacy
	}
	if strings.EqualFold(hay.Email, quiere.Email) {
		hay.Email = quiere.Email // citext
	}
	if hay == quiere {
		return nil
	}
	if _, err := c.tx.Exec(ctx, `UPDATE empresas SET ruc = $2, razon_social = $3, nombre_comercial = $4, direccion_fiscal = $5,
       ubigeo = $6, telefono = $7, email = $8::text, estado = $9, kc_org_id = $10, legacy_id = $11,
       version = version + 1, actualizado_en = now(), actualizado_por = $12
WHERE id = $1`, c.t.ID, quiere.RUC, quiere.RazonSocial, nulo(quiere.NombreComercial), quiere.DireccionFiscal, quiere.Ubigeo,
		nulo(quiere.Telefono), nulo(quiere.Email), quiere.Estado, quiere.KCOrg, quiere.LegacyID, ActorMigracion); err != nil {
		return err
	}
	c.out.Cambios.EmpresasActualizadas++
	return c.auditar(ctx, accionModificar, entidadEmpresa, c.t.ID.String(), hay, quiere)
}

// estFila: columnas comparables de establecimientos (sin codigo_sunat).
type estFila struct {
	Nombre       string `json:"nombre"`
	Codigo       string `json:"codigo"`
	Direccion    string `json:"direccion"`
	Ubigeo       string `json:"ubigeo"`
	Hereda       bool   `json:"heredaDomicilioFiscal"`
	Activo       bool   `json:"activo"`
	EsPuntoVenta bool   `json:"esPuntoVenta"`
	EsAlmacen    bool   `json:"esAlmacen"`
}

type estActual struct {
	id          uuid.UUID
	codigoSunat string
	fila        estFila
}

func (c *carga) establecimientos(ctx context.Context, e EmpresaPlan) error {
	rows, err := c.tx.Query(ctx, `SELECT id, codigo_sunat, nombre, codigo, direccion, ubigeo, hereda_domicilio_fiscal, activo,
       es_punto_venta, es_almacen, legacy_id FROM establecimientos`)
	if err != nil {
		return err
	}
	porLegacy := map[int64]estActual{}
	sunat := map[string]bool{}
	for rows.Next() {
		var (
			a      estActual
			legacy *int64
		)
		if err := rows.Scan(&a.id, &a.codigoSunat, &a.fila.Nombre, &a.fila.Codigo, &a.fila.Direccion, &a.fila.Ubigeo,
			&a.fila.Hereda, &a.fila.Activo, &a.fila.EsPuntoVenta, &a.fila.EsAlmacen, &legacy); err != nil {
			rows.Close()
			return err
		}
		sunat[a.codigoSunat] = true
		if legacy != nil {
			porLegacy[*legacy] = a
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	// Un establecimiento nuevo cuyo código SUNAT del plan ya usa otra fila
	// (creada a mano o editada, R174) recibe el siguiente libre.
	for _, ep := range e.Establecimientos {
		quiere := estFila{Nombre: ep.Nombre, Codigo: ep.Codigo, Direccion: ep.Direccion, Ubigeo: ep.Ubigeo, Hereda: ep.Hereda,
			Activo: ep.Activo, EsPuntoVenta: ep.EsPuntoVenta, EsAlmacen: ep.EsAlmacen}
		if a, ok := porLegacy[ep.LegacyID]; ok {
			c.out.Establecimientos[ep.LegacyID] = a.id
			if a.codigoSunat != CodigoDomicilio {
				quiere.Hereda = false // ORG-R6: solo el 0000 hereda
			}
			if a.fila == quiere {
				continue
			}
			if _, err := c.tx.Exec(ctx, `UPDATE establecimientos SET nombre = $2, codigo = $3, direccion = $4, ubigeo = $5,
       hereda_domicilio_fiscal = $6, activo = $7, es_punto_venta = $8, es_almacen = $9,
       version = version + 1, actualizado_en = now(), actualizado_por = $10
WHERE id = $1`, a.id, quiere.Nombre, quiere.Codigo, quiere.Direccion, quiere.Ubigeo, quiere.Hereda, quiere.Activo,
				quiere.EsPuntoVenta, quiere.EsAlmacen, ActorMigracion); err != nil {
				return fmt.Errorf("almacén %d: %w", ep.LegacyID, err)
			}
			c.out.Cambios.EstablecimientosActualizados++
			if err := c.auditar(ctx, accionModificar, entidadEstablecim, a.id.String(), a.fila, quiere); err != nil {
				return err
			}
			continue
		}
		codigo := ep.CodigoSunat
		if sunat[codigo] {
			libre, err := siguienteLibre(sunat)
			if err != nil {
				return fmt.Errorf("almacén %d: %w", ep.LegacyID, err)
			}
			c.out.Avisos = append(c.out.Avisos, Aviso{Tabla: TablaAlmacenes, LegacyID: fmt.Sprint(ep.LegacyID),
				Nota: fmt.Sprintf("código SUNAT %s ya usado en el tenant → %s", codigo, libre)})
			codigo, quiere.Hereda = libre, false
		}
		sunat[codigo] = true
		id, err := c.d.id()
		if err != nil {
			return err
		}
		if _, err := c.tx.Exec(ctx, `INSERT INTO establecimientos (id, tenant_id, nombre, codigo, codigo_sunat, es_punto_venta,
       es_almacen, direccion, ubigeo, hereda_domicilio_fiscal, activo, legacy_id, creado_por, actualizado_por)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $13)`, id, c.t.ID, quiere.Nombre, quiere.Codigo, codigo,
			quiere.EsPuntoVenta, quiere.EsAlmacen, quiere.Direccion, quiere.Ubigeo, quiere.Hereda, quiere.Activo, ep.LegacyID,
			ActorMigracion); err != nil {
			return fmt.Errorf("almacén %d: %w", ep.LegacyID, err)
		}
		c.out.Establecimientos[ep.LegacyID] = id
		c.out.Cambios.EstablecimientosCreados++
		despues := struct {
			estFila
			CodigoSunat string `json:"codigoSunat"`
		}{quiere, codigo}
		if err := c.auditar(ctx, accionCrear, entidadEstablecim, id.String(), nil, despues); err != nil {
			return err
		}
	}
	return nil
}

// siguienteLibre: el primer correlativo 0001… sin usar.
func siguienteLibre(usados map[string]bool) (string, error) {
	for n := 1; n <= maxCorrelativoSUNAT; n++ {
		if s := fmt.Sprintf("%04d", n); !usados[s] {
			return s, nil
		}
	}
	return "", errors.New("sin códigos SUNAT libres")
}

func (c *carga) tasa(ctx context.Context, t Tasa) error {
	var n int
	if err := c.tx.QueryRow(ctx, `SELECT count(*) FROM tasas_impuesto WHERE codigo_tributo = $1`, TributoIGV).Scan(&n); err != nil {
		return err
	}
	if n > 0 {
		return nil // inmutables una vez vigentes (H-ORG-04): no se tocan
	}
	id, err := c.d.id()
	if err != nil {
		return err
	}
	if _, err := c.tx.Exec(ctx, `INSERT INTO tasas_impuesto (id, tenant_id, codigo_tributo, nombre, porcentaje, vigente_desde,
       predeterminada, creado_por)
VALUES ($1, $2, $3, $4, $5::numeric, $6::date, true, $7)`, id, c.t.ID, TributoIGV, t.Nombre, t.Porcentaje, t.VigenteDesde,
		ActorMigracion); err != nil {
		return err
	}
	c.out.Cambios.TasasCreadas++
	return c.auditar(ctx, accionCrear, entidadTasa, id.String(), nil, map[string]any{
		"codigoTributo": TributoIGV, "nombre": t.Nombre, "porcentaje": t.Porcentaje,
		"vigenteDesde": t.VigenteDesde.Format("2006-01-02"), "predeterminada": true,
	})
}

func (c *carga) modulos(ctx context.Context, m Modulos) error {
	hay := map[string]bool{}
	rows, err := c.tx.Query(ctx, `SELECT modulo, habilitado FROM modulos_empresa`)
	if err != nil {
		return err
	}
	for rows.Next() {
		var (
			mod string
			hab bool
		)
		if err := rows.Scan(&mod, &hab); err != nil {
			rows.Close()
			return err
		}
		hay[mod] = hab
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	quiere := map[string]bool{}
	creados, actualizados := 0, 0
	for _, x := range m.Lista() {
		quiere[x.Modulo] = x.Habilitado
		h, ok := hay[x.Modulo]
		switch {
		case !ok:
			if _, err := c.tx.Exec(ctx, `INSERT INTO modulos_empresa (tenant_id, modulo, habilitado, actualizado_por)
VALUES ($1, $2, $3, $4)`, c.t.ID, x.Modulo, x.Habilitado, ActorMigracion); err != nil {
				return err
			}
			creados++
		case h != x.Habilitado:
			if _, err := c.tx.Exec(ctx, `UPDATE modulos_empresa SET habilitado = $2, actualizado_en = now(), actualizado_por = $3
WHERE modulo = $1`, x.Modulo, x.Habilitado, ActorMigracion); err != nil {
				return err
			}
			actualizados++
		}
	}
	if creados+actualizados == 0 {
		return nil
	}
	c.out.Cambios.ModulosCreados += creados
	c.out.Cambios.ModulosActualizados += actualizados
	accion, antes := accionCrear, any(nil)
	if len(hay) > 0 {
		accion, antes = accionModificar, hay
		// Versión por tenant de los módulos (R191): ETag de PUT /modulos.
		if _, err := c.tx.Exec(ctx, `UPDATE empresas SET version_modulos = version_modulos + 1 WHERE id = $1`, c.t.ID); err != nil {
			return err
		}
	}
	return c.auditar(ctx, accion, entidadModulos, c.t.ID.String(), antes, quiere)
}

func (c *carga) preferencias(ctx context.Context, p Preferencias) error {
	var (
		hay    Preferencias
		copias int16
	)
	err := c.tx.QueryRow(ctx, `SELECT impresion_copias, impresion_vista_previa, impresion_formato, mfa_obligatorio_admins
FROM preferencias_empresa`).Scan(&copias, &hay.VistaPrevia, &hay.Formato, &hay.MFAObligatorioAdmins)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		if _, err := c.tx.Exec(ctx, `INSERT INTO preferencias_empresa (tenant_id, impresion_copias, impresion_vista_previa,
       impresion_formato, mfa_obligatorio_admins, actualizado_por)
VALUES ($1, $2, $3, $4, $5, $6)`, c.t.ID, p.Copias, p.VistaPrevia, p.Formato, p.MFAObligatorioAdmins, ActorMigracion); err != nil {
			return err
		}
		c.out.Cambios.PreferenciasCreadas++
		return c.auditar(ctx, accionCrear, entidadPreferencias, c.t.ID.String(), nil, p)
	case err != nil:
		return err
	}
	hay.Copias = int(copias)
	if hay == p {
		return nil
	}
	if _, err := c.tx.Exec(ctx, `UPDATE preferencias_empresa SET impresion_copias = $1, impresion_vista_previa = $2,
       impresion_formato = $3, mfa_obligatorio_admins = $4, version = version + 1, actualizado_en = now(), actualizado_por = $5`,
		p.Copias, p.VistaPrevia, p.Formato, p.MFAObligatorioAdmins, ActorMigracion); err != nil {
		return err
	}
	c.out.Cambios.PreferenciasActualizadas++
	return c.auditar(ctx, accionModificar, entidadPreferencias, c.t.ID.String(), hay, p)
}

// usuarioFila: columnas comparables de usuarios_empresa ("" = NULL).
type usuarioFila struct {
	Email            string   `json:"email"`
	Nombres          string   `json:"nombres"`
	Apellidos        string   `json:"apellidos"`
	TipoDocumento    string   `json:"tipoDocumento,omitempty"`
	NumeroDocumento  string   `json:"numeroDocumento,omitempty"`
	Telefono         string   `json:"telefono,omitempty"`
	Roles            []string `json:"roles"`
	Todos            bool     `json:"todosEstablecimientos"`
	Estado           string   `json:"estado"`
	LegacyID         int64    `json:"legacyId"`
	Establecimientos []string `json:"establecimientos"`
}

func (a usuarioFila) igual(b usuarioFila) bool {
	return strings.EqualFold(a.Email, b.Email) && a.Nombres == b.Nombres && a.Apellidos == b.Apellidos &&
		a.TipoDocumento == b.TipoDocumento && a.NumeroDocumento == b.NumeroDocumento && a.Telefono == b.Telefono &&
		slices.Equal(a.Roles, b.Roles) && a.Todos == b.Todos && a.Estado == b.Estado && a.LegacyID == b.LegacyID
}

func (c *carga) usuarios(ctx context.Context, us []UsuarioPlan, subs map[int64]string) error {
	hay, err := c.usuariosActuales(ctx)
	if err != nil {
		return err
	}
	for _, u := range us {
		sub := subs[u.LegacyUserID]
		if sub == "" {
			continue
		}
		roles := slices.Clone(u.Roles)
		slices.Sort(roles)
		var ests []string
		for _, l := range u.Establecimientos {
			if id, ok := c.out.Establecimientos[l]; ok {
				ests = append(ests, id.String())
			}
		}
		slices.Sort(ests)
		quiere := usuarioFila{
			Email: u.Email, Nombres: u.Nombres, Apellidos: u.Apellidos, TipoDocumento: deref(u.TipoDocumento),
			NumeroDocumento: deref(u.NumeroDocumento), Telefono: deref(u.Telefono), Roles: roles, Todos: u.Todos,
			Estado: u.Estado, LegacyID: u.LegacyID, Establecimientos: ests,
		}
		actual, existe := hay[sub]
		switch {
		case !existe:
			if _, err := c.tx.Exec(ctx, `INSERT INTO usuarios_empresa (id, tenant_id, email, nombres, apellidos, tipo_documento,
       numero_documento, telefono, roles, todos_establecimientos, estado, legacy_id, creado_por, actualizado_por)
VALUES ($1, $2, $3::text, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $13)`, sub, c.t.ID, quiere.Email, quiere.Nombres,
				quiere.Apellidos, nulo(quiere.TipoDocumento), nulo(quiere.NumeroDocumento), nulo(quiere.Telefono), quiere.Roles,
				quiere.Todos, quiere.Estado, quiere.LegacyID, ActorMigracion); err != nil {
				return fmt.Errorf("usuario %d: %w", u.LegacyID, err)
			}
			c.out.Cambios.UsuariosCreados++
		case !actual.igual(quiere) || !slices.Equal(actual.Establecimientos, quiere.Establecimientos):
			if _, err := c.tx.Exec(ctx, `UPDATE usuarios_empresa SET email = $2::text, nombres = $3, apellidos = $4,
       tipo_documento = $5, numero_documento = $6, telefono = $7, roles = $8, todos_establecimientos = $9, estado = $10,
       legacy_id = $11, version = version + 1, actualizado_en = now(), actualizado_por = $12
WHERE id = $1`, sub, quiere.Email, quiere.Nombres, quiere.Apellidos, nulo(quiere.TipoDocumento),
				nulo(quiere.NumeroDocumento), nulo(quiere.Telefono), quiere.Roles, quiere.Todos, quiere.Estado, quiere.LegacyID,
				ActorMigracion); err != nil {
				return fmt.Errorf("usuario %d: %w", u.LegacyID, err)
			}
			c.out.Cambios.UsuariosActualizados++
		default:
			continue
		}
		if err := c.asignaciones(ctx, sub, actual.Establecimientos, ests); err != nil {
			return fmt.Errorf("usuario %d: %w", u.LegacyID, err)
		}
		accion, antes := accionCrear, any(nil)
		if existe {
			accion, antes = accionModificar, actual
		}
		if err := c.auditar(ctx, accion, entidadUsuario, sub, antes, quiere); err != nil {
			return err
		}
	}
	return nil
}

func (c *carga) usuariosActuales(ctx context.Context) (map[string]usuarioFila, error) {
	rows, err := c.tx.Query(ctx, `SELECT u.id, u.email::text, u.nombres, u.apellidos, u.tipo_documento, u.numero_documento,
       u.telefono, u.roles, u.todos_establecimientos, u.estado, u.legacy_id,
       COALESCE((SELECT array_agg(a.establecimiento_id::text ORDER BY a.establecimiento_id::text)
                 FROM usuario_establecimientos a WHERE a.usuario_id = u.id), '{}')
FROM usuarios_empresa u`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	hay := map[string]usuarioFila{}
	for rows.Next() {
		var (
			id          string
			f           usuarioFila
			td, nd, tel *string
			legacy      *int64
		)
		if err := rows.Scan(&id, &f.Email, &f.Nombres, &f.Apellidos, &td, &nd, &tel, &f.Roles, &f.Todos, &f.Estado, &legacy,
			&f.Establecimientos); err != nil {
			return nil, err
		}
		f.TipoDocumento, f.NumeroDocumento, f.Telefono = deref(td), deref(nd), deref(tel)
		slices.Sort(f.Roles)
		if len(f.Establecimientos) == 0 {
			f.Establecimientos = nil
		}
		if legacy != nil {
			f.LegacyID = *legacy
		}
		hay[id] = f
	}
	return hay, rows.Err()
}

func (c *carga) asignaciones(ctx context.Context, sub string, antes, despues []string) error {
	for _, id := range antes {
		if slices.Contains(despues, id) {
			continue
		}
		if _, err := c.tx.Exec(ctx, `DELETE FROM usuario_establecimientos WHERE usuario_id = $1 AND establecimiento_id = $2`, sub, id); err != nil {
			return err
		}
		c.out.Cambios.AsignacionesQuitadas++
	}
	for _, id := range despues {
		if slices.Contains(antes, id) {
			continue
		}
		if _, err := c.tx.Exec(ctx, `INSERT INTO usuario_establecimientos (tenant_id, usuario_id, establecimiento_id)
VALUES ($1, $2, $3)`, c.t.ID, sub, id); err != nil {
			return err
		}
		c.out.Cambios.AsignacionesAgregadas++
	}
	return nil
}

// UsuarioV2: perfil cargado (para la verificación).
type UsuarioV2 struct {
	ID       string
	LegacyID *int64
	Roles    []string
	Estado   string
}

// EstadoTenant: lo que la verificación lee de un tenant.
type EstadoTenant struct {
	Existe             bool
	RUC                string
	Ubigeo             string
	UbigeoExiste       bool
	Establecimientos   map[int64]bool // legacy → ubigeo existente
	Usuarios           []UsuarioV2
	IGVPredeterminadas int // vigentes hoy
	Snapshots          int // OrganizacionSnapshot encolados después del último cambio
	SinPublicar        int // de esos, sin publicar todavía (relay)
}

// Estado lee el tenant con RLS (solo SELECT).
func (d *Destino) Estado(ctx context.Context, tid uuid.UUID) (EstadoTenant, error) {
	var st EstadoTenant
	err := datos.InTenantTx(tenant.With(ctx, tid), d.Pool, func(tx pgx.Tx) error {
		st = EstadoTenant{Establecimientos: map[int64]bool{}}
		err := tx.QueryRow(ctx, `SELECT e.ruc, e.ubigeo, d.ubigeo IS NOT NULL
FROM empresas e LEFT JOIN distritos d ON d.ubigeo = e.ubigeo WHERE e.id = $1`, tid).Scan(&st.RUC, &st.Ubigeo, &st.UbigeoExiste)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		st.Existe = true
		rows, err := tx.Query(ctx, `SELECT s.legacy_id, d.ubigeo IS NOT NULL
FROM establecimientos s LEFT JOIN distritos d ON d.ubigeo = s.ubigeo WHERE s.legacy_id IS NOT NULL`)
		if err != nil {
			return err
		}
		for rows.Next() {
			var (
				l  int64
				ok bool
			)
			if err := rows.Scan(&l, &ok); err != nil {
				rows.Close()
				return err
			}
			st.Establecimientos[l] = ok
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		rows, err = tx.Query(ctx, `SELECT id, legacy_id, roles, estado FROM usuarios_empresa ORDER BY id`)
		if err != nil {
			return err
		}
		for rows.Next() {
			var u UsuarioV2
			if err := rows.Scan(&u.ID, &u.LegacyID, &u.Roles, &u.Estado); err != nil {
				rows.Close()
				return err
			}
			slices.Sort(u.Roles)
			st.Usuarios = append(st.Usuarios, u)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM tasas_impuesto
WHERE codigo_tributo = $1 AND predeterminada AND vigente_desde <= current_date
  AND (vigente_hasta IS NULL OR vigente_hasta >= current_date)`, TributoIGV).Scan(&st.IGVPredeterminadas); err != nil {
			return err
		}
		return tx.QueryRow(ctx, `WITH ultimo AS (SELECT GREATEST(
    (SELECT max(actualizado_en) FROM empresas), (SELECT max(actualizado_en) FROM establecimientos),
    (SELECT max(actualizado_en) FROM usuarios_empresa), (SELECT max(actualizado_en) FROM modulos_empresa),
    (SELECT max(actualizado_en) FROM preferencias_empresa), (SELECT max(creado_en) FROM tasas_impuesto)) AS t)
SELECT count(*), count(*) FILTER (WHERE o.publicado_en IS NULL)
FROM outbox o, ultimo WHERE o.tipo = $1 AND o.creado_en >= ultimo.t`, TipoSnapshot).Scan(&st.Snapshots, &st.SinPublicar)
	})
	return st, err
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

func nulo(s string) any {
	if s == "" {
		return nil
	}
	return s
}

// claves ordenadas (informes deterministas).
func claves[V any](m map[int64]V) []int64 {
	return slices.SortedFunc(maps.Keys(m), func(a, b int64) int { return cmp.Compare(a, b) })
}

// pistaOtroTenant: RUC o legacy_id ya cargados con otro tenant_id (la organización del IdP se recreó, p. ej. por
// task test:integracion) → indica cómo vaciar la BD.
func pistaOtroTenant(err error) error {
	var pe *pgconn.PgError
	if errors.As(err, &pe) && pe.Code == "23505" && strings.HasPrefix(pe.ConstraintName, "empresas_") {
		return fmt.Errorf("%w; la empresa ya está cargada con otro tenant_id: ejecute `task organizacion:vaciar -- --si` y repita", err)
	}
	return err
}
