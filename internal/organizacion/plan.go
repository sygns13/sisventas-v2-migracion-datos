// Package organizacion: módulo `organizacion` de la migración (03-organizacion
// T10, design §8; ADR-017). Planifica, desde el legado, las empresas,
// establecimientos, tasa IGV, módulos, preferencias y perfiles de usuario de
// cada tenant; los carga en la BD de Organización (rol de la app con RLS,
// upsert por legacy_id), pide un OrganizacionSnapshot por tenant y verifica
// el resultado (--verificar).
//
// Reglas (design §8; preguntas.md R171–R174, R183 y las de T10):
//   - empresas: borrado = 1 → excluida. RUC de 11 dígitos con dígito
//     verificador válido, razón social y dirección fiscal obligatorias. Ubigeo
//     por nombre normalizado de distrito_id (R183; el ubigeo de 5 caracteres
//     del legado se descarta, P-SUN-25); sin correspondencia → excluida.
//     activo = 1 → ACTIVA; si no, SUSPENDIDA.
//   - almacens → establecimientos: borrado = 1, empresa_id NULL o empresa no
//     migrada → excluido. Activo solo si borrado = 0 y activo = 1 (R171).
//     Punto de venta y almacén. codigo_sunat: 0000 al de menor id de la
//     empresa (Sede Principal, almacén 1, R172) y correlativos al resto
//     (R174). Ubigeo por nombre (sin correspondencia → excluido).
//   - configs: igv_peru (del tenant o global) → tasa IGV predeterminada
//     vigente desde la primera venta migrada (sin borradas ni INICIADO) o la
//     creación de la empresa; cajas_enabled → CAJA; activo_cpe →
//     FACTURACION_ELECTRONICA; INVENTARIO, COMPRAS y PROMOCIONES → true;
//     cant_copias_comp, vista_previa_comp y type_impresora_vtas (1 →
//     TICKET_80MM, 2 → A4) → preferencias; mfa_obligatorio_admins = false
//     (como el atributo que pone identidad). El resto no se migra (se lista).
//   - usuarios_empresa: uno por membresía del plan de identidad (mismas
//     reglas y roles, R146), con el perfil de datos_users del usuario legado
//     de esa empresa (apellidos sin el bug H-22). users.almacen_id 0 o NULL →
//     todos los establecimientos; otro → ese establecimiento si se migra.
//   - tipo_documentos: se valida que key exista en el catálogo SUNAT 06 de
//     la BD (P-DAT-13); los que no, se listan.
package organizacion

import (
	"cmp"
	"fmt"
	"net/mail"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"golang.org/x/text/unicode/norm"

	"github.com/sygns13/sisventas-v2-libs-go/peru"

	"github.com/sygns13/sisventas-v2-migracion-datos/internal/identidad"
	"github.com/sygns13/sisventas-v2-migracion-datos/internal/legado"
)

// Valores v2 (03 design §2; organizacion/internal/dominio).
const (
	EstadoActiva     = "ACTIVA"
	EstadoSuspendida = "SUSPENDIDA"
	EstadoActivo     = "ACTIVO"
	EstadoInactivo   = "INACTIVO"
	TributoIGV       = "IGV"
	FormatoTicket    = "TICKET_80MM"
	FormatoA4        = "A4"
	CodigoDomicilio  = "0000"
	PorcentajeIGV    = "18.00" // ADR-013: si el legado no trae un valor válido
)

// Límites de texto del dominio v2 (organizacion/internal/dominio): lo que
// los supera se recorta y se avisa, para que la fila siga siendo editable.
const (
	maxRazonSocial = 200
	maxDireccion   = 300
	maxTelefono    = 30
	maxNombreEst   = 100
	maxCodigoEst   = 20
	maxNombres     = 100
	maxDocumento   = 20
)

// RolesEmpresa: los 6 roles de empresa (grupos rol-* de cada organización).
var RolesEmpresa = []string{"empresa-owner", "empresa-admin", "vendedor", "cajero", "almacenero", "reportes-lectura"}

// Tablas del informe.
const (
	TablaEmpresas       = "empresas"
	TablaAlmacenes      = "almacens"
	TablaConfigs        = "configs"
	TablaPerfiles       = "datos_users"
	TablaUsuarios       = "users"
	TablaTiposDocumento = "tipo_documentos"
)

// Motivos de exclusión.
const (
	MotivoBorrado          = "borrado = 1"
	MotivoRUCInvalido      = "RUC inválido"
	MotivoSinRazonSocial   = "sin razón social"
	MotivoSinDireccion     = "sin dirección fiscal"
	MotivoUbigeo           = "ubigeo sin correspondencia INEI (corregir a mano, R183)"
	MotivoSinEmpresa       = "empresa_id NULL"
	MotivoEmpresaNoMigrada = "empresa no migrada"
	MotivoSinNombre        = "sin nombre"
	MotivoNoSeMigra        = "no se migra (design §8)"
	MotivoSinCodigoSUNAT   = "sin código válido del catálogo SUNAT 06 (P-DAT-13)"
	MotivoSinMembresia     = "el usuario no tiene membresía de empresa en el plan de identidad"
	MotivoPerfilOtraEmp    = "perfil de otra empresa que la del usuario"
	MotivoPerfilRepetido   = "perfil repetido (se usa el de menor id)"
)

// DistritoINEI: fila del catálogo de la BD destino con sus nombres.
type DistritoINEI struct {
	Ubigeo, Distrito, Provincia, Departamento string
}

// TipoDocumento del catálogo SUNAT 06 de la BD destino.
type TipoDocumento struct {
	Codigo      string
	LongitudMin *int
	LongitudMax *int
	SoloDigitos bool
}

// Catalogo: referencias de la BD destino (ubigeo INEI y SUNAT 06).
type Catalogo struct {
	ubigeos map[string]string
	existe  map[string]bool
	tipos   map[string]TipoDocumento
}

// NuevoCatalogo indexa el ubigeo por nombre normalizado.
func NuevoCatalogo(ds []DistritoINEI, tipos []TipoDocumento) Catalogo {
	c := Catalogo{ubigeos: map[string]string{}, existe: map[string]bool{}, tipos: map[string]TipoDocumento{}}
	for _, d := range ds {
		c.ubigeos[claveUbigeo(d.Departamento, d.Provincia, d.Distrito)] = d.Ubigeo
		c.existe[d.Ubigeo] = true
	}
	for _, t := range tipos {
		c.tipos[t.Codigo] = t
	}
	return c
}

// ExisteUbigeo indica si el ubigeo está en el catálogo.
func (c Catalogo) ExisteUbigeo(u string) bool { return c.existe[u] }

// Normalizar: sin tildes, en mayúsculas y con un solo espacio (R183).
func Normalizar(s string) string {
	var b strings.Builder
	for _, r := range norm.NFD.String(s) {
		if unicode.Is(unicode.Mn, r) {
			continue
		}
		b.WriteRune(unicode.ToUpper(r))
	}
	return strings.Join(strings.Fields(b.String()), " ")
}

func claveUbigeo(dep, prov, dist string) string {
	return Normalizar(dep) + "|" + Normalizar(prov) + "|" + Normalizar(dist)
}

// Exclusion: fila legado que no se migra.
type Exclusion struct {
	Tabla    string `json:"tabla"`
	LegacyID string `json:"legacy_id"`
	Motivo   string `json:"motivo"`
	Detalle  string `json:"detalle,omitempty"`
}

// Aviso: fila migrada con un ajuste que conviene revisar.
type Aviso struct {
	Tabla    string `json:"tabla"`
	LegacyID string `json:"legacy_id"`
	Nota     string `json:"nota"`
}

// Modulos de la empresa (ADR-014).
type Modulos struct {
	Inventario             bool `json:"INVENTARIO"`
	Caja                   bool `json:"CAJA"`
	Compras                bool `json:"COMPRAS"`
	Promociones            bool `json:"PROMOCIONES"`
	FacturacionElectronica bool `json:"FACTURACION_ELECTRONICA"`
}

// Lista: módulo → habilitado, en el orden del CHECK de la BD.
func (m Modulos) Lista() []struct {
	Modulo     string
	Habilitado bool
} {
	return []struct {
		Modulo     string
		Habilitado bool
	}{
		{"INVENTARIO", m.Inventario}, {"CAJA", m.Caja}, {"COMPRAS", m.Compras},
		{"PROMOCIONES", m.Promociones}, {"FACTURACION_ELECTRONICA", m.FacturacionElectronica},
	}
}

// Preferencias de la empresa (H-ORG-06).
type Preferencias struct {
	Copias               int    `json:"impresion_copias"`
	VistaPrevia          bool   `json:"impresion_vista_previa"`
	Formato              string `json:"impresion_formato"`
	MFAObligatorioAdmins bool   `json:"mfa_obligatorio_admins"`
}

// Tasa IGV predeterminada del tenant.
type Tasa struct {
	Nombre       string    `json:"nombre"`
	Porcentaje   string    `json:"porcentaje"`
	VigenteDesde time.Time `json:"vigente_desde"`
	Origen       string    `json:"origen_fecha"`
}

// EstablecimientoPlan: un almacén legado.
type EstablecimientoPlan struct {
	LegacyID     int64  `json:"legacy_id"`
	Nombre       string `json:"nombre"`
	Codigo       string `json:"codigo"`
	CodigoSunat  string `json:"codigo_sunat"`
	Direccion    string `json:"direccion"`
	Ubigeo       string `json:"ubigeo"`
	Hereda       bool   `json:"hereda_domicilio_fiscal"`
	Activo       bool   `json:"activo"`
	EsPuntoVenta bool   `json:"es_punto_venta"`
	EsAlmacen    bool   `json:"es_almacen"`
}

// UsuarioPlan: perfil de un usuario en la empresa.
type UsuarioPlan struct {
	LegacyID         int64    `json:"legacy_id"`      // usuario legado de esta empresa
	LegacyUserID     int64    `json:"legacy_user_id"` // canónico del IdP (atributo legacy_user_id)
	Email            string   `json:"email"`
	Nombres          string   `json:"nombres"`
	Apellidos        string   `json:"apellidos"`
	TipoDocumento    *string  `json:"tipo_documento,omitempty"`
	NumeroDocumento  *string  `json:"numero_documento,omitempty"`
	Telefono         *string  `json:"telefono,omitempty"`
	Roles            []string `json:"roles"`
	Estado           string   `json:"estado"`
	Todos            bool     `json:"todos_establecimientos"`
	Establecimientos []int64  `json:"establecimientos_legacy,omitempty"`
}

// EmpresaPlan: un tenant.
type EmpresaPlan struct {
	LegacyID         int64                 `json:"legacy_id"`
	Organizacion     identidad.EmpresaPlan `json:"organizacion"`
	RUC              string                `json:"ruc"`
	RazonSocial      string                `json:"razon_social"`
	NombreComercial  *string               `json:"nombre_comercial,omitempty"`
	DireccionFiscal  string                `json:"direccion_fiscal"`
	Ubigeo           string                `json:"ubigeo"`
	Telefono         *string               `json:"telefono,omitempty"`
	Email            *string               `json:"email,omitempty"`
	Estado           string                `json:"estado"`
	Establecimientos []EstablecimientoPlan `json:"establecimientos"`
	Tasa             Tasa                  `json:"tasa_igv"`
	Modulos          Modulos               `json:"modulos"`
	Preferencias     Preferencias          `json:"preferencias"`
	Usuarios         []UsuarioPlan         `json:"usuarios"`
}

// Conteo de una tabla legado: leídas = migradas + excluidas.
type Conteo struct {
	Leidas    int `json:"leidas"`
	Migradas  int `json:"migradas"`
	Excluidas int `json:"excluidas"`
}

// Plan de la carga (lo que informa --dry-run).
type Plan struct {
	Empresas  []EmpresaPlan     `json:"empresas"`
	Excluidos []Exclusion       `json:"excluidos"`
	Avisos    []Aviso           `json:"avisos"`
	Conteos   map[string]Conteo `json:"conteos"`
	Identidad identidad.Plan    `json:"-"`
}

// Planificar arma el plan (función pura). hoy: fecha de la corrida (último
// recurso para la vigencia del IGV).
func Planificar(d legado.DatosOrganizacion, cat Catalogo, hoy time.Time) Plan {
	p := Plan{Excluidos: []Exclusion{}, Avisos: []Aviso{}, Conteos: map[string]Conteo{}}
	p.Identidad = identidad.Planificar(d.Identidad)
	orgs := map[int64]identidad.EmpresaPlan{}
	for _, o := range p.Identidad.Empresas {
		orgs[o.LegacyID] = o
	}

	excluir := func(tabla string, id any, motivo, detalle string) {
		p.Excluidos = append(p.Excluidos, Exclusion{Tabla: tabla, LegacyID: fmt.Sprint(id), Motivo: motivo, Detalle: detalle})
	}
	avisar := func(tabla string, id any, format string, args ...any) {
		p.Avisos = append(p.Avisos, Aviso{Tabla: tabla, LegacyID: fmt.Sprint(id), Nota: fmt.Sprintf(format, args...)})
	}
	ubigeo := func(distrito *int64) (string, string) {
		if distrito == nil {
			return "", "distrito_id NULL"
		}
		x, ok := d.Distritos[*distrito]
		if !ok {
			return "", fmt.Sprintf("distrito_id %d inexistente", *distrito)
		}
		if u, ok := cat.ubigeos[claveUbigeo(x.Departamento, x.Provincia, x.Nombre)]; ok {
			return u, ""
		}
		return "", fmt.Sprintf("distrito_id %d: %s / %s / %s", *distrito, x.Departamento, x.Provincia, x.Nombre)
	}

	// Empresas.
	porID := map[int64]*EmpresaPlan{}
	for _, e := range d.Empresas {
		ep, motivo, detalle := planEmpresa(e, orgs, ubigeo, func(f string, a ...any) { avisar(TablaEmpresas, e.ID, f, a...) })
		if motivo != "" {
			excluir(TablaEmpresas, e.ID, motivo, detalle)
			continue
		}
		ep.Tasa = planTasa(e, d, hoy, func(f string, a ...any) { avisar(TablaConfigs, "igv_peru", f, a...) })
		ep.Modulos, ep.Preferencias = planConfig(e, d.Configs, func(f string, a ...any) { avisar(TablaConfigs, e.ID, f, a...) })
		p.Empresas = append(p.Empresas, ep)
	}
	for i := range p.Empresas {
		porID[p.Empresas[i].LegacyID] = &p.Empresas[i]
	}
	p.Conteos[TablaEmpresas] = Conteo{Leidas: len(d.Empresas), Migradas: len(p.Empresas), Excluidas: len(d.Empresas) - len(p.Empresas)}

	// Configs que no se migran (por clave, una vez).
	usadas := map[string]bool{"igv_peru": true, "cajas_enabled": true, "cant_copias_comp": true, "vista_previa_comp": true, "type_impresora_vtas": true}
	cfgMig := 0
	for _, c := range d.Configs {
		id := fmt.Sprintf("%s@%d", c.Clave, c.EmpresaID)
		switch {
		case c.Borrado != nil && *c.Borrado == 1:
			excluir(TablaConfigs, id, MotivoBorrado, "")
		case !usadas[c.Clave]:
			excluir(TablaConfigs, id, MotivoNoSeMigra, motivoConfig(c.Clave))
		case c.EmpresaID != 0 && porID[c.EmpresaID] == nil:
			excluir(TablaConfigs, id, MotivoEmpresaNoMigrada, "")
		default:
			cfgMig++
		}
	}
	p.Conteos[TablaConfigs] = Conteo{Leidas: len(d.Configs), Migradas: cfgMig, Excluidas: len(d.Configs) - cfgMig}

	// Almacenes.
	almMig := planAlmacenes(d, porID, ubigeo, excluir, avisar)
	p.Conteos[TablaAlmacenes] = Conteo{Leidas: len(d.Almacenes), Migradas: almMig, Excluidas: len(d.Almacenes) - almMig}

	// Tipos de documento.
	tipos := map[int64]string{}
	tdMig := 0
	for _, t := range d.TiposDocumento {
		_, ok := cat.tipos[t.Clave]
		switch {
		case t.Borrado != nil && *t.Borrado == 1:
			excluir(TablaTiposDocumento, t.ID, MotivoBorrado, "key "+t.Clave)
		case !ok:
			excluir(TablaTiposDocumento, t.ID, MotivoSinCodigoSUNAT, "key "+t.Clave)
		default:
			tipos[t.ID] = t.Clave
			tdMig++
		}
	}
	p.Conteos[TablaTiposDocumento] = Conteo{Leidas: len(d.TiposDocumento), Migradas: tdMig, Excluidas: len(d.TiposDocumento) - tdMig}

	// Usuarios y perfiles.
	planUsuarios(&p, d, cat, porID, tipos, excluir, avisar)

	slices.SortStableFunc(p.Excluidos, func(a, b Exclusion) int {
		return cmp.Or(cmp.Compare(a.Tabla, b.Tabla), compararID(a.LegacyID, b.LegacyID))
	})
	slices.SortStableFunc(p.Avisos, func(a, b Aviso) int {
		return cmp.Or(cmp.Compare(a.Tabla, b.Tabla), compararID(a.LegacyID, b.LegacyID), cmp.Compare(a.Nota, b.Nota))
	})
	return p
}

func compararID(a, b string) int {
	x, e1 := strconv.ParseInt(a, 10, 64)
	y, e2 := strconv.ParseInt(b, 10, 64)
	if e1 == nil && e2 == nil {
		return cmp.Compare(x, y)
	}
	return cmp.Compare(a, b)
}

func planEmpresa(e legado.EmpresaOrg, orgs map[int64]identidad.EmpresaPlan, ubigeo func(*int64) (string, string), avisar func(string, ...any)) (EmpresaPlan, string, string) {
	if esUno(e.Borrado) {
		return EmpresaPlan{}, MotivoBorrado, ""
	}
	if peru.ValidarRUC(e.RUC) != nil {
		return EmpresaPlan{}, MotivoRUCInvalido, e.RUC
	}
	rs := cmp.Or(e.RazonSocial, e.NombreComercial)
	if rs == "" {
		return EmpresaPlan{}, MotivoSinRazonSocial, ""
	}
	if e.Direccion == "" {
		return EmpresaPlan{}, MotivoSinDireccion, ""
	}
	u, det := ubigeo(e.DistritoID)
	if u == "" {
		return EmpresaPlan{}, MotivoUbigeo, det
	}
	org, ok := orgs[e.ID]
	if !ok { // empresa sin usuarios: identidad no la planificó; organizacion crea su organización
		org = identidad.EmpresaPlan{LegacyID: e.ID, RUC: e.RUC, Nombre: rs}
	}
	ep := EmpresaPlan{
		LegacyID: e.ID, Organizacion: org, RUC: e.RUC,
		RazonSocial:     recortar(rs, maxRazonSocial, "razón social", avisar),
		NombreComercial: opcional(e.NombreComercial, maxRazonSocial, "nombre comercial", avisar),
		DireccionFiscal: recortar(e.Direccion, maxDireccion, "dirección fiscal", avisar),
		Ubigeo:          u,
		Telefono:        opcional(e.Telefono, maxTelefono, "teléfono", avisar),
		Estado:          EstadoActiva,
	}
	if e.Email != "" {
		if a, err := mail.ParseAddress(e.Email); err == nil && a.Address == e.Email {
			ep.Email = &e.Email
		} else {
			avisar("email inválido %q: no se migra", e.Email)
		}
	}
	if !esUno(e.Activo) {
		ep.Estado = EstadoSuspendida
		avisar("activo != 1 → SUSPENDIDA")
	}
	return ep, "", ""
}

// TasaIGV: porcentaje de la tasa predeterminada que se migra para una empresa
// (configs.igv_peru, del tenant o global). ok = falso: el valor del legado no
// es válido y rige PorcentajeIGV. También la usa inventario (costos sin IGV).
func TasaIGV(configs []legado.Config, empresa int64) (pct, valor string, ok bool) {
	propia := false
	for _, c := range configs {
		if c.Clave != "igv_peru" || esUno(c.Borrado) {
			continue
		}
		if c.EmpresaID == empresa {
			valor, propia = c.Valor, true
		} else if c.EmpresaID == 0 && !propia {
			valor = c.Valor
		}
	}
	if pct, ok = porcentaje(valor); !ok {
		pct = PorcentajeIGV
	}
	return pct, valor, ok
}

func planTasa(e legado.EmpresaOrg, d legado.DatosOrganizacion, hoy time.Time, avisar func(string, ...any)) Tasa {
	pct, valor, ok := TasaIGV(d.Configs, e.ID)
	if !ok {
		avisar("empresa %d: igv_peru %q no válido → %s (ADR-013)", e.ID, valor, PorcentajeIGV)
	}
	t := Tasa{Nombre: "IGV " + strings.TrimSuffix(strings.TrimSuffix(pct, "0"), ".0") + " %", Porcentaje: pct}
	if pct == PorcentajeIGV {
		t.Nombre = "IGV 18 %" // = dominio.NombreTasaIGV de organizacion
	}
	t.VigenteDesde, t.Origen = legado.InicioVigencia(d.PrimeraVenta, e.ID, e.CreadoEn, hoy)
	if t.Origen == legado.OrigenCorrida {
		avisar("empresa %d: sin ventas ni created_at → IGV vigente desde la fecha de la corrida", e.ID)
	}
	return t
}

// porcentaje: "18" → "18.00"; falso si no es número en (0, 100) con hasta 2
// decimales (L7).
func porcentaje(v string) (string, bool) {
	f, err := strconv.ParseFloat(strings.ReplaceAll(strings.TrimSpace(v), ",", "."), 64)
	if err != nil || f <= 0 || f >= 100 {
		return "", false
	}
	s := strconv.FormatFloat(f, 'f', 2, 64)
	if g, _ := strconv.ParseFloat(s, 64); g != f {
		return "", false
	}
	return s, true
}

func planConfig(e legado.EmpresaOrg, cfgs []legado.Config, avisar func(string, ...any)) (Modulos, Preferencias) {
	valor := func(clave string) (string, bool) { // la del tenant pisa a la global
		v, ok := "", false
		for _, c := range cfgs {
			if c.Clave != clave || esUno(c.Borrado) {
				continue
			}
			if c.EmpresaID == e.ID {
				return c.Valor, true
			}
			if c.EmpresaID == 0 {
				v, ok = c.Valor, true
			}
		}
		return v, ok
	}
	bandera := func(clave string, defecto bool) bool {
		v, ok := valor(clave)
		switch {
		case !ok:
			return defecto
		case v == "1":
			return true
		case v == "0":
			return false
		}
		avisar("%s = %q no es 0/1 → %v", clave, v, defecto)
		return defecto
	}
	m := Modulos{Inventario: true, Compras: true, Promociones: true, Caja: bandera("cajas_enabled", true),
		FacturacionElectronica: esUno(e.ActivoCPE)}
	pr := Preferencias{Copias: 1, VistaPrevia: bandera("vista_previa_comp", true), Formato: FormatoTicket}
	if v, ok := valor("cant_copias_comp"); ok {
		if n, err := strconv.Atoi(v); err == nil && n >= 0 && n <= 5 {
			pr.Copias = n
		} else {
			avisar("cant_copias_comp = %q fuera de 0..5 → 1", v)
		}
	}
	if v, ok := valor("type_impresora_vtas"); ok {
		switch v {
		case "1":
			pr.Formato = FormatoTicket
		case "2":
			pr.Formato = FormatoA4
		default:
			avisar("type_impresora_vtas = %q desconocido → %s", v, FormatoTicket)
		}
	}
	return m, pr
}

func motivoConfig(clave string) string {
	switch {
	case clave == "change_pen_usd":
		return "moneda PEN"
	case strings.HasPrefix(clave, "impresora_"):
		return "impresora local"
	case clave == "url_consulta_cpe":
		return "lo configura Facturación (11)"
	}
	return "clave sin destino"
}

func planAlmacenes(d legado.DatosOrganizacion, porID map[int64]*EmpresaPlan, ubigeo func(*int64) (string, string),
	excluir func(string, any, string, string), avisar func(string, any, string, ...any)) int {
	migrados := 0
	nombres, codigos := map[int64]map[string]bool{}, map[int64]map[string]bool{}
	for _, a := range d.Almacenes { // en orden de id
		switch {
		case esUno(a.Borrado):
			excluir(TablaAlmacenes, a.ID, MotivoBorrado, "")
			continue
		case a.EmpresaID == nil:
			excluir(TablaAlmacenes, a.ID, MotivoSinEmpresa, "")
			continue
		case porID[*a.EmpresaID] == nil:
			excluir(TablaAlmacenes, a.ID, MotivoEmpresaNoMigrada, fmt.Sprintf("empresa %d", *a.EmpresaID))
			continue
		case a.Nombre == "":
			excluir(TablaAlmacenes, a.ID, MotivoSinNombre, "")
			continue
		}
		emp := porID[*a.EmpresaID]
		av := func(f string, args ...any) { avisar(TablaAlmacenes, a.ID, f, args...) }
		ep := EstablecimientoPlan{
			LegacyID: a.ID, EsPuntoVenta: true, EsAlmacen: true,
			Activo: a.Borrado != nil && *a.Borrado == 0 && esUno(a.Activo),
		}
		principal := len(emp.Establecimientos) == 0
		if principal {
			ep.CodigoSunat = CodigoDomicilio
		} else {
			ep.CodigoSunat = fmt.Sprintf("%04d", len(emp.Establecimientos))
		}
		dir := a.Direccion
		u := ""
		if a.DistritoID != nil {
			var det string
			if u, det = ubigeo(a.DistritoID); u == "" {
				excluir(TablaAlmacenes, a.ID, MotivoUbigeo, det)
				continue
			}
		}
		switch {
		case dir == "" && u == "" && principal:
			ep.Hereda = true
			av("sin dirección ni distrito → hereda el domicilio fiscal (0000, ORG-R6)")
		case dir == "" || u == "":
			if dir == "" {
				av("sin dirección → la del domicilio fiscal")
			}
			if u == "" {
				av("distrito_id NULL → el ubigeo del domicilio fiscal")
			}
		}
		ep.Direccion = recortar(cmp.Or(dir, emp.DireccionFiscal), maxDireccion, "dirección", av)
		ep.Ubigeo = cmp.Or(u, emp.Ubigeo)
		if ep.Hereda {
			ep.Direccion, ep.Ubigeo = emp.DireccionFiscal, emp.Ubigeo
		}
		ep.Nombre = unico(nombres, emp.LegacyID, recortar(a.Nombre, maxNombreEst, "nombre", av), a.ID, maxNombreEst, "nombre", av)
		codigo := a.Codigo
		if codigo == "" {
			codigo = fmt.Sprintf("ALM-%d", a.ID)
			av("sin código → %s", codigo)
		}
		ep.Codigo = unico(codigos, emp.LegacyID, recortar(codigo, maxCodigoEst, "código", av), a.ID, maxCodigoEst, "código", av)
		if !ep.Activo {
			av("borrado = %s, activo = %s → inactivo (R171)", ptrTexto(a.Borrado), ptrTexto(a.Activo))
		}
		emp.Establecimientos = append(emp.Establecimientos, ep)
		migrados++
	}
	for _, emp := range porID {
		if len(emp.Establecimientos) == 0 {
			avisar(TablaEmpresas, emp.LegacyID, "sin almacenes migrados: el tenant queda sin establecimiento 0000")
		}
	}
	return migrados
}

// unico: el texto, o con el sufijo "-<id legado>" si ya está en la empresa
// (sin distinguir mayúsculas, como los índices únicos de la BD).
func unico(usados map[int64]map[string]bool, emp int64, v string, id int64, maxRunas int, campo string, avisar func(string, ...any)) string {
	if usados[emp] == nil {
		usados[emp] = map[string]bool{}
	}
	if usados[emp][strings.ToLower(v)] {
		suf := fmt.Sprintf("-%d", id)
		nuevo := truncar(v, maxRunas-utf8.RuneCountInString(suf)) + suf
		avisar("%s repetido %q → %q", campo, v, nuevo)
		v = nuevo
	}
	usados[emp][strings.ToLower(v)] = true
	return v
}

func planUsuarios(p *Plan, d legado.DatosOrganizacion, cat Catalogo, porID map[int64]*EmpresaPlan, tipos map[int64]string,
	excluir func(string, any, string, string), avisar func(string, any, string, ...any)) {
	usuarios := map[int64]legado.Usuario{}
	for _, u := range d.Identidad.Usuarios {
		usuarios[u.ID] = u
	}
	excluidoIdentidad := map[int64]string{}
	for _, x := range p.Identidad.Excluidos {
		excluidoIdentidad[x.LegacyUserID] = x.Motivo
	}

	// Perfil por usuario legado: el de menor id no borrado (como identidad).
	perfil := map[int64]legado.Perfil{}
	perfilUsado := map[int64]bool{}
	for _, pf := range d.Perfiles {
		if esUno(pf.Borrado) {
			continue
		}
		if _, ok := perfil[pf.UserID]; !ok {
			perfil[pf.UserID] = pf
		}
	}

	// Membresías del plan de identidad → usuarios_empresa.
	migrados := 0
	for _, up := range p.Identidad.Usuarios {
		for _, m := range up.Membresias {
			emp := porID[m.LegacyEmpresaID]
			if emp == nil {
				continue // la empresa no se migra: ya está en excluidos (empresas)
			}
			var lu legado.Usuario
			for _, id := range up.LegacyUserIDs { // el de menor id con esta empresa
				if u := usuarios[id]; u.EmpresaID != nil && *u.EmpresaID == m.LegacyEmpresaID {
					lu = u
					break
				}
			}
			av := func(f string, args ...any) { avisar(TablaUsuarios, lu.ID, f, args...) }
			u := UsuarioPlan{
				LegacyID: lu.ID, LegacyUserID: up.LegacyUserID, Email: up.Email,
				Nombres: up.Nombre, Apellidos: up.Apellido, Roles: m.Roles, Estado: EstadoInactivo,
			}
			if up.Habilitado {
				u.Estado = EstadoActivo
			}
			if pf, ok := perfil[lu.ID]; ok {
				switch {
				case pf.EmpresaID == nil:
					av("perfil %d con empresa_id NULL: no se migra (nombre del IdP)", pf.ID)
				case *pf.EmpresaID != m.LegacyEmpresaID:
					av("perfil %d de la empresa %d: no se usa", pf.ID, *pf.EmpresaID)
				default:
					perfilUsado[pf.ID] = true
					if pf.Nombres != "" {
						u.Nombres = pf.Nombres
					}
					if ap := strings.TrimSpace(pf.ApellidoPaterno + " " + pf.ApellidoMaterno); ap != "" {
						u.Apellidos = ap
					}
					u.Telefono = opcional(pf.Telefono, maxTelefono, "teléfono", av)
					u.TipoDocumento, u.NumeroDocumento = documento(pf, tipos, cat, av)
				}
			} else {
				av("sin perfil (datos_users): nombre y apellidos del IdP")
			}
			u.Nombres = recortar(u.Nombres, maxNombres, "nombres", av)
			u.Apellidos = recortar(u.Apellidos, maxNombres, "apellidos", av)
			if u.Nombres == "" || u.Apellidos == "" {
				av("nombres o apellidos vacíos: completarlos en la v2")
			}
			planAsignacion(&u, d.AlmacenUsuario[lu.ID], emp, av)
			emp.Usuarios = append(emp.Usuarios, u)
			migrados++
		}
	}
	for _, emp := range porID {
		documentosUnicos(emp, avisar)
		slices.SortFunc(emp.Usuarios, func(a, b UsuarioPlan) int { return cmp.Compare(a.LegacyID, b.LegacyID) })
	}
	p.Conteos[TablaUsuarios] = Conteo{Leidas: len(d.Identidad.Usuarios), Migradas: migrados, Excluidas: len(d.Identidad.Usuarios) - migrados}

	// Perfiles no usados, con su motivo.
	vistos := map[int64]bool{}
	for _, pf := range d.Perfiles {
		switch {
		case perfilUsado[pf.ID]:
		case esUno(pf.Borrado):
			excluir(TablaPerfiles, pf.ID, MotivoBorrado, "")
		case vistos[pf.UserID]:
			excluir(TablaPerfiles, pf.ID, MotivoPerfilRepetido, fmt.Sprintf("usuario %d", pf.UserID))
		case pf.EmpresaID == nil:
			excluir(TablaPerfiles, pf.ID, MotivoSinEmpresa, fmt.Sprintf("usuario %d", pf.UserID))
		case excluidoIdentidad[pf.UserID] != "":
			excluir(TablaPerfiles, pf.ID, "usuario excluido en identidad: "+excluidoIdentidad[pf.UserID], fmt.Sprintf("usuario %d", pf.UserID))
		case porID[*pf.EmpresaID] == nil:
			excluir(TablaPerfiles, pf.ID, MotivoEmpresaNoMigrada, fmt.Sprintf("empresa %d", *pf.EmpresaID))
		default:
			motivo := MotivoSinMembresia
			if u, ok := usuarios[pf.UserID]; ok && u.EmpresaID != nil && *u.EmpresaID != *pf.EmpresaID {
				motivo = MotivoPerfilOtraEmp
			}
			excluir(TablaPerfiles, pf.ID, motivo, fmt.Sprintf("usuario %d", pf.UserID))
		}
		if !esUno(pf.Borrado) {
			vistos[pf.UserID] = true
		}
	}
	usados := len(perfilUsado)
	p.Conteos[TablaPerfiles] = Conteo{Leidas: len(d.Perfiles), Migradas: usados, Excluidas: len(d.Perfiles) - usados}

	// Usuarios legado que no llegan a ningún tenant (los excluye identidad o
	// son platform-admin, sin perfil de empresa).
	for _, u := range d.Identidad.Usuarios {
		if usuarioMigrado(p, u.ID) {
			continue
		}
		motivo := excluidoIdentidad[u.ID]
		switch {
		case motivo != "":
			motivo = "excluido en identidad: " + motivo
		case esPlataforma(p.Identidad, u.ID):
			motivo = "platform-admin (sin empresa)"
		case fusionado(p.Identidad, u.ID) != 0:
			motivo = fmt.Sprintf("fusionado por email con el usuario %d (identidad)", fusionado(p.Identidad, u.ID))
		case u.EmpresaID != nil && porID[*u.EmpresaID] == nil:
			motivo = MotivoEmpresaNoMigrada
		default:
			motivo = "sin membresía de empresa"
		}
		excluir(TablaUsuarios, u.ID, motivo, "")
	}
}

func usuarioMigrado(p *Plan, id int64) bool {
	for _, e := range p.Empresas {
		for _, u := range e.Usuarios {
			if u.LegacyID == id {
				return true
			}
		}
	}
	return false
}

// fusionado: el usuario legado canónico con el que identidad fusionó a id
// (mismo email y misma empresa), o 0.
func fusionado(ip identidad.Plan, id int64) int64 {
	for _, u := range ip.Usuarios {
		if u.LegacyUserID != id && slices.Contains(u.LegacyUserIDs, id) {
			return u.LegacyUserID
		}
	}
	return 0
}

func esPlataforma(ip identidad.Plan, id int64) bool {
	for _, u := range ip.Usuarios {
		if u.Plataforma && slices.Contains(u.LegacyUserIDs, id) {
			return true
		}
	}
	return false
}

// documento: tipo (código SUNAT 06) y número, validados como el dominio v2
// (longitud y solo dígitos del catálogo; DNI y RUC con libs-go/peru). Si no
// valen, ninguno de los dos (la BD exige ambos o ninguno).
func documento(pf legado.Perfil, tipos map[int64]string, cat Catalogo, avisar func(string, ...any)) (*string, *string) {
	if pf.Documento == "" {
		return nil, nil
	}
	if pf.TipoDocumentoID == nil {
		avisar("documento sin tipo: no se migra")
		return nil, nil
	}
	codigo, ok := tipos[*pf.TipoDocumentoID]
	if !ok {
		avisar("tipo de documento %d sin código SUNAT 06: documento no migrado", *pf.TipoDocumentoID)
		return nil, nil
	}
	td := cat.tipos[codigo]
	n := utf8.RuneCountInString(pf.Documento)
	valido := n <= maxDocumento &&
		(!td.SoloDigitos || soloDigitos(pf.Documento)) &&
		(td.LongitudMin == nil || n >= *td.LongitudMin) && (td.LongitudMax == nil || n <= *td.LongitudMax)
	switch codigo {
	case "1":
		valido = valido && peru.ValidarDNI(pf.Documento) == nil
	case "6":
		valido = valido && peru.ValidarRUC(pf.Documento) == nil
	}
	if !valido {
		avisar("documento tipo %s inválido: no se migra", codigo)
		return nil, nil
	}
	num := pf.Documento
	return &codigo, &num
}

// documentosUnicos: (tipo, número) es único por empresa; el repetido se
// migra sin documento.
func documentosUnicos(emp *EmpresaPlan, avisar func(string, any, string, ...any)) {
	vistos := map[string]bool{}
	for i := range emp.Usuarios {
		u := &emp.Usuarios[i]
		if u.TipoDocumento == nil {
			continue
		}
		k := *u.TipoDocumento + "|" + *u.NumeroDocumento
		if vistos[k] {
			avisar(TablaUsuarios, u.LegacyID, "documento repetido en la empresa: no se migra")
			u.TipoDocumento, u.NumeroDocumento = nil, nil
			continue
		}
		vistos[k] = true
	}
}

func planAsignacion(u *UsuarioPlan, alm *int64, emp *EmpresaPlan, avisar func(string, ...any)) {
	switch {
	case alm == nil:
		u.Todos = true
		avisar("almacen_id NULL → todos los establecimientos (como 0)")
	case *alm == 0:
		u.Todos = true
	default:
		for _, e := range emp.Establecimientos {
			if e.LegacyID == *alm {
				u.Establecimientos = []int64{*alm}
				return
			}
		}
		avisar("almacen_id %d no migrado → sin establecimientos asignados", *alm)
	}
}

func esUno(v *int) bool { return v != nil && *v == 1 }

func ptrTexto(v *int) string {
	if v == nil {
		return "NULL"
	}
	return strconv.Itoa(*v)
}

func soloDigitos(s string) bool {
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return s != ""
}

func truncar(s string, maxRunas int) string {
	if maxRunas <= 0 {
		return ""
	}
	r := []rune(s)
	if len(r) <= maxRunas {
		return s
	}
	return strings.TrimSpace(string(r[:maxRunas]))
}

func recortar(s string, maxRunas int, campo string, avisar func(string, ...any)) string {
	t := truncar(s, maxRunas)
	if t != s {
		avisar("%s de más de %d caracteres: recortado", campo, maxRunas)
	}
	return t
}

func opcional(s string, maxRunas int, campo string, avisar func(string, ...any)) *string {
	if s == "" {
		return nil
	}
	t := recortar(s, maxRunas, campo, avisar)
	return &t
}

// Resumen del plan.
func (p Plan) Resumen() map[string]int {
	r := map[string]int{"empresas": len(p.Empresas), "excluidos": len(p.Excluidos), "avisos": len(p.Avisos)}
	for _, e := range p.Empresas {
		r["establecimientos"] += len(e.Establecimientos)
		r["usuarios"] += len(e.Usuarios)
	}
	return r
}
