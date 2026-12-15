package identidad

import (
	"bytes"
	"reflect"
	"strings"
	"testing"

	"github.com/sygns13/sisventas-v2-migracion-datos/internal/legado"
)

func i(n int) *int       { return &n }
func i64(n int64) *int64 { return &n }

func usuario(id int64, email string, tipo int, empresa *int64) legado.Usuario {
	return legado.Usuario{ID: id, Nombre: "user" + string(rune('a'+id%26)), Email: email, TipoUserID: tipo,
		EmpresaID: empresa, Activo: i(1), Borrado: i(0)}
}

// Los 6 usuarios del snapshot local (seguridad.md §3.1; formas, no datos reales).
func datosSnapshot() legado.Datos {
	return legado.Datos{
		Empresas: []legado.Empresa{{ID: 1, RUC: "20000000001", RazonSocial: "Empresa Uno S.A.C.", Activo: i(1), Borrado: i(0)}},
		Usuarios: []legado.Usuario{
			usuario(1, "admin@x.test", 1, nil),
			usuario(2, "admin2@x.test", 5, i64(1)),
			usuario(3, "user3@x.test", 6, nil),
			usuario(4, "userv1@x.test", 9, i64(1)),
			usuario(7, "userjuan@x.test", 6, i64(1)),
			usuario(8, "qwer@x.test", 7, i64(1)),
		},
	}
}

func porLegacy(p Plan, id int64) *UsuarioPlan {
	for k := range p.Usuarios {
		if p.Usuarios[k].LegacyUserID == id {
			return &p.Usuarios[k]
		}
	}
	return nil
}

func TestPlanificar_Snapshot(t *testing.T) {
	p := Planificar(datosSnapshot())
	if p.Leidos != 6 || len(p.Usuarios) != 6 || len(p.Excluidos) != 0 || len(p.Duplicados) != 0 || len(p.Empresas) != 1 {
		t.Fatalf("resumen = %v", p.Resumen())
	}
	casos := map[int64]struct {
		plataforma bool
		roles      []string
	}{
		1: {true, nil},                        // tipo 1
		3: {true, nil},                        // tipo 6 sin empresa → platform-admin (R146)
		2: {false, []string{"empresa-owner"}}, // tipo 5
		4: {false, []string{"almacenero"}},    // tipo 9
		7: {false, []string{"empresa-admin"}}, // tipo 6
		8: {false, []string{"vendedor"}},      // tipo 7
	}
	for id, c := range casos {
		u := porLegacy(p, id)
		if u == nil {
			t.Fatalf("falta %d", id)
		}
		if u.Plataforma != c.plataforma || !u.Habilitado {
			t.Errorf("%d: plataforma=%v habilitado=%v", id, u.Plataforma, u.Habilitado)
		}
		if c.plataforma {
			if len(u.Membresias) != 0 {
				t.Errorf("%d: platform-admin con membresías %v", id, u.Membresias)
			}
			continue
		}
		want := []Membresia{{LegacyEmpresaID: 1, Roles: c.roles}}
		if !reflect.DeepEqual(u.Membresias, want) {
			t.Errorf("%d: membresías = %v, quiero %v", id, u.Membresias, want)
		}
	}
	if !strings.Contains(strings.Join(porLegacy(p, 3).Notas, ";"), "R146") {
		t.Errorf("usuario 3 sin nota R146: %v", porLegacy(p, 3).Notas)
	}
}

func TestPlanificar_Reglas(t *testing.T) {
	d := datosSnapshot()
	d.Empresas = append(d.Empresas,
		legado.Empresa{ID: 2, RUC: "20000000002", RazonSocial: "Empresa Dos", Borrado: i(0)},
		legado.Empresa{ID: 3, RUC: "20000000003", RazonSocial: "Borrada", Borrado: i(1)},
		legado.Empresa{ID: 4, RUC: "20000000004", NombreComercial: "Comercial Cuatro", Borrado: i(0)},
	)
	borrado := usuario(20, "borrado@x.test", 7, i64(1))
	borrado.Borrado = i(1)
	inactivo := usuario(27, "inactivo@x.test", 8, i64(2))
	inactivo.Activo = i(0)
	d.Usuarios = append(d.Usuarios,
		borrado,
		usuario(21, "", 7, i64(1)),                 // sin email
		usuario(22, "no es email", 7, i64(1)),      // inválido
		usuario(23, "tipo4@x.test", 4, i64(1)),     // rol sin mapeo
		usuario(24, "tipo11@x.test", 11, i64(1)),   // rol sin mapeo
		usuario(25, "cajero@x.test", 8, nil),       // rol de empresa sin empresa (no admin)
		usuario(26, "fantasma@x.test", 7, i64(99)), // empresa inexistente
		inactivo, // deshabilitado
		usuario(28, "en-borrada@x.test", 7, i64(3)),   // empresa borrada
		usuario(29, "Dup@X.test", 7, i64(1)),          // duplicado (mayúsculas) → fusionado
		usuario(30, "dup@x.test", 8, i64(2)),          //
		usuario(31, "dup@x.test", 10, i64(1)),         // mismo email, misma empresa → roles unidos
		usuario(32, "mezcla@x.test", 2, nil),          // plataforma + empresa con el mismo email
		usuario(33, "mezcla@x.test", 7, i64(1)),       //
		usuario(34, "plat-con-emp@x.test", 3, i64(1)), // plataforma con empresa → se ignora la empresa
		usuario(35, "solo4@x.test", 7, i64(4)),        // nombre de empresa desde nombre_comercial
	)
	p := Planificar(d)

	motivos := map[int64]string{}
	for _, x := range p.Excluidos {
		motivos[x.LegacyUserID] = x.Motivo
	}
	want := map[int64]string{
		20: MotivoBorrado, 21: MotivoSinEmail, 22: MotivoEmailInvalido, 23: MotivoRolSinMapeo, 24: MotivoRolSinMapeo,
		25: MotivoSinEmpresa, 26: MotivoEmpresaNoValida, 28: MotivoEmpresaNoValida, 32: MotivoConflicto, 33: MotivoConflicto,
	}
	if !reflect.DeepEqual(motivos, want) {
		t.Errorf("excluidos = %v\nquiero      %v", motivos, want)
	}

	dup := porLegacy(p, 29)
	if dup == nil || dup.Email != "dup@x.test" || !reflect.DeepEqual(dup.LegacyUserIDs, []int64{29, 30, 31}) {
		t.Fatalf("fusionado = %+v", dup)
	}
	wantM := []Membresia{{1, []string{"reportes-lectura", "vendedor"}}, {2, []string{"cajero"}}}
	if !reflect.DeepEqual(dup.Membresias, wantM) {
		t.Errorf("membresías fusionadas = %v", dup.Membresias)
	}
	if porLegacy(p, 30) != nil || porLegacy(p, 31) != nil {
		t.Error("los duplicados no se fusionaron en el de menor id")
	}
	if len(p.Duplicados) != 2 || p.Duplicados[0].Resultado != "fusionado" || p.Duplicados[1].Resultado != MotivoConflicto {
		t.Errorf("duplicados = %+v", p.Duplicados)
	}

	if u := porLegacy(p, 27); u == nil || u.Habilitado {
		t.Errorf("inactivo = %+v", u)
	}
	if u := porLegacy(p, 34); u == nil || !u.Plataforma || len(u.Membresias) != 0 || len(u.Notas) == 0 {
		t.Errorf("plataforma con empresa = %+v", u)
	}
	nombres := map[int64]string{}
	for _, e := range p.Empresas {
		nombres[e.LegacyID] = e.Nombre
	}
	if !reflect.DeepEqual(nombres, map[int64]string{1: "Empresa Uno S.A.C.", 2: "Empresa Dos", 4: "Comercial Cuatro"}) {
		t.Errorf("empresas = %v (la borrada y las sin usuarios no van)", nombres)
	}
}

func TestPlanificar_Nombres(t *testing.T) {
	conPerfil := usuario(1, "a@x.test", 7, i64(1))
	conPerfil.TienePerfil, conPerfil.Nombres = true, "Juan"
	conPerfil.ApellidoPaterno, conPerfil.ApellidoMaterno = "Pérez", "García"
	sinPerfil := usuario(2, "b@x.test", 7, i64(1))
	sinPerfil.Nombre = "loginb"
	d := legado.Datos{Empresas: datosSnapshot().Empresas, Usuarios: []legado.Usuario{conPerfil, sinPerfil}}
	p := Planificar(d)
	if u := porLegacy(p, 1); u.Nombre != "Juan" || u.Apellido != "Pérez García" || len(u.Notas) != 0 {
		t.Errorf("con perfil = %+v (H-22: paterno + materno)", u)
	}
	if u := porLegacy(p, 2); u.Nombre != "loginb" || u.Apellido != "" || u.UsernameLegado != "loginb" || len(u.Notas) != 1 {
		t.Errorf("sin perfil = %+v", u)
	}
}

func TestPlanificar_NombresEmpresaRepetidos(t *testing.T) {
	d := legado.Datos{
		Empresas: []legado.Empresa{{ID: 1, RazonSocial: "Igual"}, {ID: 2, RazonSocial: "igual"}},
		Usuarios: []legado.Usuario{usuario(1, "a@x.test", 7, i64(1)), usuario(2, "b@x.test", 7, i64(2))},
	}
	p := Planificar(d)
	if p.Empresas[0].Nombre != "Igual (legado 1)" || p.Empresas[1].Nombre != "igual (legado 2)" {
		t.Errorf("empresas = %+v", p.Empresas)
	}
}

func TestEscribirPlan(t *testing.T) {
	d := datosSnapshot()
	d.Usuarios = append(d.Usuarios, usuario(23, "tipo4@x.test", 4, i64(1)), usuario(29, "d@x.test", 7, i64(1)), usuario(30, "D@x.test", 8, i64(1)))
	var b bytes.Buffer
	if err := EscribirPlan(&b, Planificar(d)); err != nil {
		t.Fatal(err)
	}
	s := b.String()
	for _, want := range []string{"9 usuarios leídos → 7 a cargar (2 platform-admin, 5 de empresa), 1 excluidos, 1 emails duplicados, 1 organizaciones",
		"rol sin mapeo", "29,30", "empresa 1: cajero,vendedor", "platform-admin"} {
		if !strings.Contains(s, want) {
			t.Errorf("falta %q en:\n%s", want, s)
		}
	}
}
