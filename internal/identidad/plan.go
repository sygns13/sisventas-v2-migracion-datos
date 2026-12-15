// Package identidad: módulo `identidad` de la migración (02-identidad T7,
// H-IDN-08, design §6.4 y §7). Planifica, a partir de los usuarios y empresas
// del legado, qué usuarios, organizaciones y grupos rol-* se crean en el IdP,
// y los carga por la Admin API con la cuenta svc-migracion.
//
// Reglas (preguntas.md R146–R149):
//   - borrado = 1 → excluido (P-SEG-15).
//   - tipo_users 1, 2, 3 → platform-admin, sin empresa (P-SEG-03).
//   - tipo_users 5..10 → rol de empresa (§6.4) en la organización de empresa_id.
//     Sin empresa: 5 y 6 (owner/admin) → platform-admin (P-SEG-04, usuario 3);
//     7..10 → excluido.
//   - tipo_users 4, 11 y otros → excluido (rol sin mapeo).
//   - Mismo email (sin distinguir mayúsculas) → un usuario con una membresía
//     por empresa y roles por empresa (R53/R54). Si mezcla plataforma y empresa,
//     se excluyen todos (conflicto).
//   - activo = 1 → habilitado; si no, deshabilitado.
//   - Nombre y apellidos de datos_users (corrige el bug H-22); sin perfil, el
//     nombre es el username legado.
package identidad

import (
	"cmp"
	"fmt"
	"net/mail"
	"slices"
	"strings"

	"github.com/sygns13/sisventas-v2-migracion-datos/internal/legado"
)

// PlatformAdmin: rol de realm de la plataforma (sin empresa).
const PlatformAdmin = "platform-admin"

// RolesEmpresa: tipo_users 5..10 → roles del cliente sisventas-api (§6.4).
var RolesEmpresa = map[int]string{
	5:  "empresa-owner",
	6:  "empresa-admin",
	7:  "vendedor",
	8:  "cajero",
	9:  "almacenero",
	10: "reportes-lectura",
}

// TiposPlataforma: tipo_users 1 (Superadministrador), 2 (Administrador) y 3
// (Operario técnico) → platform-admin (R146).
var TiposPlataforma = map[int]bool{1: true, 2: true, 3: true}

// TiposAdminSinEmpresa: roles de empresa que, sin empresa, pasan a
// platform-admin (R146: gestiona configuraciones sin empresa a cargo).
var TiposAdminSinEmpresa = map[int]bool{5: true, 6: true}

// Motivos de exclusión (H-IDN-08).
const (
	MotivoBorrado         = "borrado = 1"
	MotivoSinEmail        = "sin email"
	MotivoEmailInvalido   = "email inválido"
	MotivoRolSinMapeo     = "rol sin mapeo"
	MotivoSinEmpresa      = "rol de empresa sin empresa"
	MotivoEmpresaNoValida = "empresa inexistente o borrada"
	MotivoConflicto       = "email repetido entre plataforma y empresa"
)

// Membresia en una empresa (organización) con sus roles de sisventas-api.
type Membresia struct {
	LegacyEmpresaID int64    `json:"legacy_empresa_id"`
	Roles           []string `json:"roles"`
}

// UsuarioPlan: un usuario del IdP.
type UsuarioPlan struct {
	// LegacyUserID canónico (el menor de LegacyUserIDs): atributo
	// legacy_user_id del IdP y clave de idempotencia.
	LegacyUserID   int64       `json:"legacy_user_id"`
	LegacyUserIDs  []int64     `json:"legacy_user_ids"`
	Email          string      `json:"email"`
	Nombre         string      `json:"nombre"`
	Apellido       string      `json:"apellido"`
	UsernameLegado string      `json:"username_legado"`
	Habilitado     bool        `json:"habilitado"`
	Plataforma     bool        `json:"platform_admin"`
	Membresias     []Membresia `json:"membresias,omitempty"`
	Notas          []string    `json:"notas,omitempty"`
}

// EmpresaPlan: una organización del IdP.
type EmpresaPlan struct {
	LegacyID int64  `json:"legacy_empresa_id"`
	RUC      string `json:"ruc"`
	Nombre   string `json:"nombre"`
}

// Excluido: usuario legado que no se carga.
type Excluido struct {
	LegacyUserID int64  `json:"legacy_user_id"`
	Email        string `json:"email"`
	TipoUserID   int    `json:"tipo_user_id"`
	Motivo       string `json:"motivo"`
}

// Duplicado: email compartido por varios usuarios legado.
type Duplicado struct {
	Email         string  `json:"email"`
	LegacyUserIDs []int64 `json:"legacy_user_ids"`
	Resultado     string  `json:"resultado"` // "fusionado" o el motivo de exclusión
}

// Plan de la carga (lo que informa --dry-run).
type Plan struct {
	Leidos     int           `json:"usuarios_leidos"`
	Empresas   []EmpresaPlan `json:"empresas"`
	Usuarios   []UsuarioPlan `json:"usuarios"`
	Excluidos  []Excluido    `json:"excluidos"`
	Duplicados []Duplicado   `json:"duplicados"`
}

// candidato: un usuario legado que pasó los filtros individuales.
type candidato struct {
	u          legado.Usuario
	email      string
	plataforma bool
	rol        string // rol de empresa (si no es plataforma)
	nota       string
}

// Planificar arma el plan (función pura).
func Planificar(d legado.Datos) Plan {
	p := Plan{Leidos: len(d.Usuarios), Excluidos: []Excluido{}, Duplicados: []Duplicado{}}
	empresas := map[int64]legado.Empresa{}
	for _, e := range d.Empresas {
		empresas[e.ID] = e
	}
	excluir := func(u legado.Usuario, motivo string) {
		p.Excluidos = append(p.Excluidos, Excluido{LegacyUserID: u.ID, Email: u.Email, TipoUserID: u.TipoUserID, Motivo: motivo})
	}

	porEmail := map[string][]candidato{}
	var orden []string
	for _, u := range d.Usuarios {
		c, motivo := clasificar(u, empresas)
		if motivo != "" {
			excluir(u, motivo)
			continue
		}
		if _, ok := porEmail[c.email]; !ok {
			orden = append(orden, c.email)
		}
		porEmail[c.email] = append(porEmail[c.email], c)
	}

	usadas := map[int64]bool{}
	for _, email := range orden {
		cs := porEmail[email]
		if len(cs) > 1 {
			ids := make([]int64, len(cs))
			for i, c := range cs {
				ids[i] = c.u.ID
			}
			slices.Sort(ids)
			dup := Duplicado{Email: email, LegacyUserIDs: ids, Resultado: "fusionado"}
			if mezclaPlataforma(cs) {
				dup.Resultado = MotivoConflicto
				for _, c := range cs {
					excluir(c.u, MotivoConflicto)
				}
				p.Duplicados = append(p.Duplicados, dup)
				continue
			}
			p.Duplicados = append(p.Duplicados, dup)
		}
		up := fusionar(cs)
		for _, m := range up.Membresias {
			usadas[m.LegacyEmpresaID] = true
		}
		p.Usuarios = append(p.Usuarios, up)
	}

	for _, e := range d.Empresas {
		if usadas[e.ID] {
			p.Empresas = append(p.Empresas, EmpresaPlan{LegacyID: e.ID, RUC: e.RUC, Nombre: nombreEmpresa(e)})
		}
	}
	desambiguarNombres(p.Empresas)
	slices.SortFunc(p.Usuarios, func(a, b UsuarioPlan) int { return cmp.Compare(a.LegacyUserID, b.LegacyUserID) })
	slices.SortFunc(p.Excluidos, func(a, b Excluido) int { return cmp.Compare(a.LegacyUserID, b.LegacyUserID) })
	return p
}

func clasificar(u legado.Usuario, empresas map[int64]legado.Empresa) (candidato, string) {
	if u.Borrado != nil && *u.Borrado == 1 {
		return candidato{}, MotivoBorrado
	}
	email := strings.ToLower(strings.TrimSpace(u.Email))
	if email == "" {
		return candidato{}, MotivoSinEmail
	}
	if a, err := mail.ParseAddress(email); err != nil || a.Address != email {
		return candidato{}, MotivoEmailInvalido
	}
	c := candidato{u: u, email: email}
	switch rol, deEmpresa := RolesEmpresa[u.TipoUserID]; {
	case TiposPlataforma[u.TipoUserID]:
		c.plataforma = true
		if u.EmpresaID != nil {
			c.nota = fmt.Sprintf("empresa %d ignorada: platform-admin no tiene empresa", *u.EmpresaID)
		}
	case deEmpresa && u.EmpresaID == nil:
		if !TiposAdminSinEmpresa[u.TipoUserID] {
			return candidato{}, MotivoSinEmpresa
		}
		c.plataforma = true
		c.nota = fmt.Sprintf("%s sin empresa → platform-admin (R146)", rol)
	case deEmpresa:
		e, ok := empresas[*u.EmpresaID]
		if !ok || (e.Borrado != nil && *e.Borrado == 1) {
			return candidato{}, MotivoEmpresaNoValida
		}
		c.rol = rol
	default:
		return candidato{}, MotivoRolSinMapeo
	}
	return c, ""
}

func mezclaPlataforma(cs []candidato) bool {
	plat, emp := false, false
	for _, c := range cs {
		if c.plataforma {
			plat = true
		} else {
			emp = true
		}
	}
	return plat && emp
}

// fusionar une los candidatos de un mismo email (ya validados: todos de
// plataforma o todos de empresa).
func fusionar(cs []candidato) UsuarioPlan {
	slices.SortFunc(cs, func(a, b candidato) int { return cmp.Compare(a.u.ID, b.u.ID) })
	base := cs[0]
	for _, c := range cs { // prefiere el de menor id con perfil
		if c.u.TienePerfil {
			base = c
			break
		}
	}
	up := UsuarioPlan{
		LegacyUserID:   cs[0].u.ID,
		Email:          cs[0].email,
		UsernameLegado: cs[0].u.Nombre,
		Plataforma:     cs[0].plataforma,
	}
	up.Nombre, up.Apellido = nombres(base.u)
	if !base.u.TienePerfil {
		up.Notas = append(up.Notas, "sin perfil (datos_users): nombre = username legado; el IdP pide el apellido en el primer login")
	}
	roles := map[int64][]string{}
	for _, c := range cs {
		up.LegacyUserIDs = append(up.LegacyUserIDs, c.u.ID)
		if c.u.Activo != nil && *c.u.Activo == 1 {
			up.Habilitado = true
		}
		if c.nota != "" {
			up.Notas = append(up.Notas, c.nota)
		}
		if !c.plataforma {
			e := *c.u.EmpresaID
			if !slices.Contains(roles[e], c.rol) {
				roles[e] = append(roles[e], c.rol)
			}
		}
	}
	if !up.Habilitado {
		up.Notas = append(up.Notas, "activo != 1 → deshabilitado")
	}
	for e, rs := range roles {
		slices.Sort(rs)
		up.Membresias = append(up.Membresias, Membresia{LegacyEmpresaID: e, Roles: rs})
	}
	slices.SortFunc(up.Membresias, func(a, b Membresia) int { return cmp.Compare(a.LegacyEmpresaID, b.LegacyEmpresaID) })
	return up
}

// nombres: firstName y lastName del IdP. lastName = apellido paterno +
// materno de datos_users (el legado ponía el paterno dos veces, H-22).
func nombres(u legado.Usuario) (string, string) {
	if !u.TienePerfil || u.Nombres == "" {
		ap := strings.TrimSpace(u.ApellidoPaterno + " " + u.ApellidoMaterno)
		return u.Nombre, ap
	}
	return u.Nombres, strings.TrimSpace(u.ApellidoPaterno + " " + u.ApellidoMaterno)
}

func nombreEmpresa(e legado.Empresa) string {
	switch {
	case e.RazonSocial != "":
		return e.RazonSocial
	case e.NombreComercial != "":
		return e.NombreComercial
	default:
		return fmt.Sprintf("Empresa legado %d", e.ID)
	}
}

// desambiguarNombres: el nombre de una organización es único en el realm.
func desambiguarNombres(es []EmpresaPlan) {
	cuenta := map[string]int{}
	for _, e := range es {
		cuenta[strings.ToLower(e.Nombre)]++
	}
	for i := range es {
		if cuenta[strings.ToLower(es[i].Nombre)] > 1 {
			es[i].Nombre = fmt.Sprintf("%s (legado %d)", es[i].Nombre, es[i].LegacyID)
		}
	}
}

// Resumen del plan para el informe.
func (p Plan) Resumen() map[string]int {
	plat, emp := 0, 0
	for _, u := range p.Usuarios {
		if u.Plataforma {
			plat++
		} else {
			emp++
		}
	}
	return map[string]int{
		"usuarios_leidos":     p.Leidos,
		"usuarios_a_cargar":   len(p.Usuarios),
		"platform_admin":      plat,
		"usuarios_de_empresa": emp,
		"excluidos":           len(p.Excluidos),
		"emails_duplicados":   len(p.Duplicados),
		"organizaciones":      len(p.Empresas),
	}
}
