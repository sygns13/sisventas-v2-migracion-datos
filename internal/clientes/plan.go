// Package clientes: módulo `clientes` de la migración (05-clientes T8, design
// §7; ADR-017). Planifica los clientes de cada tenant desde el legado, los
// carga en la BD de Clientes (rol de la app con RLS, upsert por legacy_id),
// pide un ClientesSnapshot por tenant y verifica el resultado (--verificar).
//
// Reglas (design §7; preguntas.md R407–R412):
//   - borrado = 1, empresa_id NULL o empresa inexistente → no se migra. Todo lo
//     excluido se lista con su motivo.
//   - activo = 2 con documento "-" (el cliente por defecto de la venta) →
//     "Clientes varios" del tenant. Toda empresa migrada tiene el suyo, aunque
//     no lo tenga en el legado. En los demás, activo solo con activo = 1.
//   - tipo_documento_id → código del catálogo 06, por tipo_documentos.key.
//   - Documento normalizado (R371). Si no cumple CLI-R2 → inactivo y listado.
//   - Sin nombre → "SIN NOMBRE", inactivo y listado.
//   - correo1 y correo2 → correos[]; los inválidos o repetidos se descartan con
//     un aviso.
//   - Documento repetido entre clientes vivos, o más de un cliente por defecto
//     → la empresa no se carga (Bloqueos).
package clientes

import (
	"cmp"
	"fmt"
	"net/mail"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"github.com/sygns13/sisventas-v2-libs-go/peru"

	"github.com/sygns13/sisventas-v2-migracion-datos/internal/legado"
)

// TablaClientes: única tabla legada del módulo.
const TablaClientes = "clientes"

// "Clientes varios" (CLI-R4, R370) y el nombre de los que no tienen.
const (
	VariosTipo   = "0"
	VariosNumero = "-"
	VariosNombre = "Clientes varios"
	SinNombre    = "SIN NOMBRE"
)

// Motivos de exclusión.
const (
	MotivoBorrado          = "borrado = 1"
	MotivoSinEmpresa       = "empresa_id NULL"
	MotivoEmpresaNoMigrada = "empresa inexistente o borrada"
	MotivoTipoDocumento    = "tipo de documento sin equivalente en el catálogo 06"
	MotivoSinDocumento     = "sin número de documento"
)

// maxCorreo: largo máximo de un correo en el dominio v2.
const maxCorreo = 254

// Catalogo: catálogo SUNAT 06 activo de la BD destino, por código.
type Catalogo map[string]peru.Tipo

// valida aplica CLI-R2 a un número ya normalizado.
func (c Catalogo) valida(tipo, numero string) error {
	t, ok := c[tipo]
	if !ok {
		return fmt.Errorf("tipo de documento %q fuera del catálogo 06", tipo)
	}
	return peru.ValidarDocumento(t, numero)
}

// ClientePlan: cliente a cargar; los textos vacíos son NULL.
type ClientePlan struct {
	LegacyID      int64    `json:"legacy_id"`
	TipoDocumento string   `json:"tipo_documento"`
	Numero        string   `json:"numero_documento"`
	Nombre        string   `json:"nombre"`
	Direccion     string   `json:"direccion,omitempty"`
	Correos       []string `json:"correos"`
	Telefono      string   `json:"telefono,omitempty"`
	Activo        bool     `json:"activo"`
}

// EmpresaPlan: los clientes de un tenant. VariosLegacyID: su cliente por
// defecto en el legado (nil = no tiene; "Clientes varios" se crea igual).
type EmpresaPlan struct {
	LegacyID       int64         `json:"legacy_empresa_id"`
	VariosLegacyID *int64        `json:"legacy_clientes_varios_id"`
	Clientes       []ClientePlan `json:"clientes"`
	Bloqueos       []string      `json:"bloqueos"` // no vacío = la empresa no se carga
}

// Excluido: fila del legado que no se migra.
type Excluido struct {
	LegacyID int64  `json:"legacy_id"`
	Motivo   string `json:"motivo"`
}

// Aviso: cliente migrado con un ajuste.
type Aviso struct {
	LegacyID int64  `json:"legacy_id"`
	Nota     string `json:"nota"`
}

// Invalido: cliente migrado inactivo porque su documento no cumple CLI-R2.
type Invalido struct {
	LegacyID      int64  `json:"legacy_id"`
	TipoDocumento string `json:"tipo_documento"`
	Numero        string `json:"numero_documento"`
	Nombre        string `json:"nombre"`
	Motivo        string `json:"motivo"`
}

// Conteo: Leidas = Migradas + Excluidas (Migradas incluye el cliente por defecto).
type Conteo struct {
	Leidas    int `json:"leidas"`
	Migradas  int `json:"migradas"`
	Excluidas int `json:"excluidas"`
}

// Plan de carga (puro: no toca nada).
type Plan struct {
	Empresas   []EmpresaPlan `json:"empresas"`
	Excluidos  []Excluido    `json:"excluidos"`
	Invalidos  []Invalido    `json:"documentos_invalidos"`
	Avisos     []Aviso       `json:"avisos"`
	Conteo     Conteo        `json:"conteo"`
	catalogo06 Catalogo
}

// Planificar arma el plan desde lo leído del legado y el catálogo 06 de la BD
// destino.
func Planificar(d legado.DatosClientes, cat Catalogo) Plan {
	p := Plan{Empresas: []EmpresaPlan{}, Excluidos: []Excluido{}, Invalidos: []Invalido{}, Avisos: []Aviso{}, catalogo06: cat}
	empresas := map[int64]*EmpresaPlan{}
	for _, e := range d.Empresas {
		if !es(e.Borrado, 1) {
			empresas[e.ID] = &EmpresaPlan{LegacyID: e.ID, Clientes: []ClientePlan{}, Bloqueos: []string{}}
		}
	}
	tipos := map[int64]string{}
	for _, t := range d.TiposDocumento {
		if _, ok := cat[t.Clave]; ok {
			tipos[t.ID] = t.Clave
		}
	}

	for _, c := range d.Clientes {
		p.Conteo.Leidas++
		e, motivo := empresaDe(c, empresas)
		if motivo == "" && !esVarios(c) {
			var x ClientePlan
			if x, motivo = p.cliente(c, tipos); motivo == "" {
				e.Clientes = append(e.Clientes, x)
			}
		}
		if motivo != "" {
			p.Conteo.Excluidas++
			p.Excluidos = append(p.Excluidos, Excluido{LegacyID: c.ID, Motivo: motivo})
			continue
		}
		p.Conteo.Migradas++
		if esVarios(c) {
			if e.VariosLegacyID != nil {
				e.Bloqueos = append(e.Bloqueos, fmt.Sprintf("más de un cliente por defecto (activo = 2, documento \"-\"): %d y %d", *e.VariosLegacyID, c.ID))
				continue
			}
			e.VariosLegacyID = &c.ID
		}
	}

	for _, e := range empresas {
		e.repetidos()
		p.Empresas = append(p.Empresas, *e)
	}
	slices.SortFunc(p.Empresas, func(a, b EmpresaPlan) int { return cmp.Compare(a.LegacyID, b.LegacyID) })
	return p
}

func empresaDe(c legado.Cliente, empresas map[int64]*EmpresaPlan) (*EmpresaPlan, string) {
	switch {
	case es(c.Borrado, 1):
		return nil, MotivoBorrado
	case c.EmpresaID == nil:
		return nil, MotivoSinEmpresa
	}
	if e := empresas[*c.EmpresaID]; e != nil {
		return e, ""
	}
	return nil, MotivoEmpresaNoMigrada
}

// esVarios: el cliente por defecto de la venta (VentaServiceImpl:312).
func esVarios(c legado.Cliente) bool {
	return es(c.Activo, 2) && peru.Normalizar(c.Documento) == VariosNumero
}

// cliente transforma una fila viva; devuelve el motivo si no se migra.
func (p *Plan) cliente(c legado.Cliente, tipos map[int64]string) (ClientePlan, string) {
	x := ClientePlan{LegacyID: c.ID, Numero: peru.Normalizar(c.Documento), Nombre: p.limpiar(c.ID, "nombre", c.Nombre),
		Direccion: p.limpiar(c.ID, "dirección", c.Direccion), Telefono: p.limpiar(c.ID, "teléfono", c.Telefono),
		Correos: []string{}, Activo: es(c.Activo, 1)}
	if c.TipoDocumentoID != nil {
		x.TipoDocumento = tipos[*c.TipoDocumentoID]
	}
	switch {
	case x.TipoDocumento == "":
		return x, MotivoTipoDocumento
	case x.Numero == "":
		return x, MotivoSinDocumento
	}
	if x.Numero != c.Documento {
		p.avisar(c.ID, "número de documento normalizado (sin espacios, en mayúsculas)")
	}
	if !x.Activo {
		p.avisar(c.ID, "inactivo: activo = %s en el legado", texto(c.Activo))
	}
	if x.Nombre == "" {
		x.Nombre, x.Activo = SinNombre, false
		p.avisar(c.ID, "sin nombre: se migra como %q e inactivo", SinNombre)
	}
	for i, correo := range c.Correos {
		switch {
		case correo == "":
		case len(correo) > maxCorreo || !correoValido(correo):
			p.avisar(c.ID, "correo%d inválido, descartado: %q", i+1, correo)
		case slices.ContainsFunc(x.Correos, func(o string) bool { return strings.EqualFold(o, correo) }):
			p.avisar(c.ID, "correo%d repetido, descartado", i+1)
		default:
			x.Correos = append(x.Correos, correo)
		}
	}
	if err := p.catalogo06.valida(x.TipoDocumento, x.Numero); err != nil {
		x.Activo = false
		p.Invalidos = append(p.Invalidos, Invalido{LegacyID: c.ID, TipoDocumento: x.TipoDocumento, Numero: x.Numero, Nombre: x.Nombre, Motivo: err.Error()})
	}
	return x, ""
}

// limpiar cambia por espacios los caracteres de control: el dominio v2 no los
// admite.
func (p *Plan) limpiar(id int64, campo, v string) string {
	if !strings.ContainsFunc(v, unicode.IsControl) {
		return v
	}
	p.avisar(id, "%s con caracteres de control: se cambian por espacios", campo)
	return strings.TrimSpace(strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, v))
}

func (p *Plan) avisar(id int64, format string, args ...any) {
	p.Avisos = append(p.Avisos, Aviso{LegacyID: id, Nota: fmt.Sprintf(format, args...)})
}

// repetidos bloquea la empresa si dos clientes tienen el mismo documento
// (CLI-R1, activos o no).
func (e *EmpresaPlan) repetidos() {
	vistos := map[[2]string]int64{}
	for _, c := range e.Clientes {
		k := [2]string{c.TipoDocumento, c.Numero}
		if otro, ok := vistos[k]; ok {
			e.Bloqueos = append(e.Bloqueos, fmt.Sprintf("los clientes %d y %d tienen el mismo documento", otro, c.LegacyID))
			continue
		}
		vistos[k] = c.LegacyID
	}
}

// correoValido: igual que clientes/internal/dominio/texto.go.
func correoValido(v string) bool {
	a, err := mail.ParseAddress(v)
	return err == nil && a.Name == "" && a.Address == v && !strings.ContainsFunc(v, unicode.IsSpace)
}

func es(v *int, n int) bool { return v != nil && *v == n }

func texto(v *int) string {
	if v == nil {
		return "NULL"
	}
	return strconv.Itoa(*v)
}
