package organizacion

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sygns13/sisventas-v2-migracion-datos/internal/legado"
)

func ip(v int) *int      { return &v }
func i64(v int64) *int64 { return &v }

var hoy = time.Date(2026, 12, 19, 15, 0, 0, 0, time.UTC)

func catalogoPrueba() Catalogo {
	ocho := 8
	return NuevoCatalogo([]DistritoINEI{
		{Ubigeo: "020101", Distrito: "HUARAZ", Provincia: "HUARAZ", Departamento: "ANCASH"},
		{Ubigeo: "050202", Distrito: "CHUSCHI", Provincia: "CANGALLO", Departamento: "AYACUCHO"},
	}, []TipoDocumento{
		{Codigo: "1", LongitudMin: &ocho, LongitudMax: &ocho, SoloDigitos: true},
		{Codigo: "6", SoloDigitos: true},
	})
}

// datosPrueba: forma del snapshot real (empresa 1, almacenes, configs,
// usuarios) más casos sintéticos de cada regla.
func datosPrueba() legado.DatosOrganizacion {
	creada := time.Date(2020, 1, 2, 10, 0, 0, 0, time.UTC)
	return legado.DatosOrganizacion{
		Identidad: legado.Datos{
			Empresas: []legado.Empresa{
				{ID: 1, RUC: "10473316400", RazonSocial: "Empreza Prueba 1", Activo: ip(1), Borrado: ip(0)},
				{ID: 2, RUC: "20100000009", RazonSocial: "Borrada", Activo: ip(1), Borrado: ip(1)},
			},
			Usuarios: []legado.Usuario{
				{ID: 1, Nombre: "admin", Email: "admin@ejemplo.test", TipoUserID: 1, Activo: ip(1), Borrado: ip(0)},
				{ID: 2, Nombre: "owner", Email: "owner@ejemplo.test", TipoUserID: 5, EmpresaID: i64(1), Activo: ip(1), Borrado: ip(0), TienePerfil: true, Nombres: "Ana", ApellidoPaterno: "Paz"},
				{ID: 4, Nombre: "vend", Email: "vend@ejemplo.test", TipoUserID: 7, EmpresaID: i64(1), Activo: ip(1), Borrado: ip(0)},
				{ID: 7, Nombre: "caja", Email: "caja@ejemplo.test", TipoUserID: 8, EmpresaID: i64(1), Activo: ip(1), Borrado: ip(0)},
				{ID: 8, Nombre: "alm", Email: "alm@ejemplo.test", TipoUserID: 9, EmpresaID: i64(1), Activo: ip(1), Borrado: ip(0)},
				{ID: 9, Nombre: "inact", Email: "inact@ejemplo.test", TipoUserID: 7, EmpresaID: i64(1), Activo: ip(0), Borrado: ip(0)},
				{ID: 10, Nombre: "borr", Email: "borr@ejemplo.test", TipoUserID: 7, EmpresaID: i64(1), Activo: ip(1), Borrado: ip(1)},
				{ID: 11, Nombre: "dup", Email: "VEND@ejemplo.test", TipoUserID: 10, EmpresaID: i64(1), Activo: ip(1), Borrado: ip(0)},
			},
		},
		Empresas: []legado.EmpresaOrg{
			{ID: 1, RUC: "10473316400", RazonSocial: "Empreza Prueba 1", NombreComercial: "Construyendo", Direccion: "Psje. bautista 345",
				Telefono: "425895", Email: "empresa@mail.com", Activo: ip(1), Borrado: ip(0), ActivoCPE: ip(1), Ubigeo: "02001", DistritoID: i64(85), CreadoEn: &creada},
			{ID: 2, RUC: "20100000009", RazonSocial: "Borrada", Direccion: "x", Borrado: ip(1), DistritoID: i64(85)},
			{ID: 3, RUC: "20100000001", RazonSocial: "RUC malo", Direccion: "x", Borrado: ip(0), DistritoID: i64(85)},
			{ID: 4, RUC: "20600000005", RazonSocial: "Sin usuarios", Direccion: "Av. 1", Activo: ip(0), Borrado: ip(0), DistritoID: i64(456), Email: "malo@"},
			{ID: 5, RUC: "20600000005", RazonSocial: "Ubigeo raro", Direccion: "x", Borrado: ip(0), DistritoID: i64(999)},
		},
		Distritos: map[int64]legado.Distrito{
			85:  {ID: 85, Nombre: "Huaráz", Provincia: "HUARAZ", Departamento: "Áncash"},
			456: {ID: 456, Nombre: "CHUSCHI", Provincia: "CANGALLO", Departamento: "AYACUCHO"},
			999: {ID: 999, Nombre: "INEXISTENTE", Provincia: "HUARAZ", Departamento: "ANCASH"},
		},
		Almacenes: []legado.Almacen{
			{ID: 1, Nombre: "Sede Principal", Direccion: "Psje. bautista 345", EmpresaID: i64(1), Activo: ip(1), Borrado: ip(2), DistritoID: i64(85), Codigo: "12"},
			{ID: 2, Nombre: "Tienda 2", Direccion: "Jr. 2", EmpresaID: i64(1), Activo: ip(1), Borrado: ip(0), DistritoID: i64(456), Codigo: "2"},
			{ID: 3, Nombre: "Borrado", EmpresaID: i64(1), Activo: ip(1), Borrado: ip(1), DistritoID: i64(85), Codigo: "3"},
			{ID: 4, Nombre: "Sin empresa", Activo: ip(1), Borrado: ip(0), DistritoID: i64(85), Codigo: "4"},
			{ID: 5, Nombre: "Ubigeo raro", Direccion: "x", EmpresaID: i64(1), Activo: ip(1), Borrado: ip(0), DistritoID: i64(999), Codigo: "5"},
			{ID: 6, Nombre: "TIENDA 2", Direccion: "Jr. 6", EmpresaID: i64(1), Borrado: ip(0), DistritoID: i64(85)},
			{ID: 7, Nombre: "Sin dirección", EmpresaID: i64(1), Activo: ip(1), Borrado: ip(0), Codigo: "2"},
			{ID: 8, Nombre: "De la 2", EmpresaID: i64(2), Activo: ip(1), Borrado: ip(0), Codigo: "8"},
		},
		Configs: []legado.Config{
			{Clave: "cajas_enabled", Valor: "0", EmpresaID: 1, Borrado: ip(0)},
			{Clave: "cant_copias_comp", Valor: "2", EmpresaID: 1, Borrado: ip(0)},
			{Clave: "change_pen_usd", Valor: "3.60", EmpresaID: 0, Borrado: ip(0)},
			{Clave: "igv_peru", Valor: "18", EmpresaID: 0, Borrado: ip(0)},
			{Clave: "impresora_tikets", Valor: "Ninguno", EmpresaID: 1, Borrado: ip(0)},
			{Clave: "type_impresora_vtas", Valor: "2", EmpresaID: 1, Borrado: ip(0)},
			{Clave: "url_consulta_cpe", Valor: "https://x", EmpresaID: 1, Borrado: ip(0)},
			{Clave: "vista_previa_comp", Valor: "1", EmpresaID: 1, Borrado: ip(0)},
		},
		Perfiles: []legado.Perfil{
			{ID: 1, UserID: 1, Nombres: "Admin", Borrado: ip(0)},
			{ID: 2, UserID: 2, EmpresaID: i64(1), Nombres: "Ana María", ApellidoPaterno: "Paz", ApellidoMaterno: "Soto", TipoDocumentoID: i64(2), Documento: "12345678", Telefono: "999", Activo: ip(1), Borrado: ip(0)},
			{ID: 3, UserID: 4, EmpresaID: i64(1), Nombres: "Vero", ApellidoPaterno: "Ríos", TipoDocumentoID: i64(2), Documento: "1234"},
			{ID: 4, UserID: 7, EmpresaID: i64(1), Nombres: "Caja", ApellidoPaterno: "Uno", TipoDocumentoID: i64(2), Documento: "12345678"},
			{ID: 5, UserID: 10, EmpresaID: i64(1), Nombres: "Borr", Borrado: ip(0)},
			{ID: 6, UserID: 2, EmpresaID: i64(1), Nombres: "Otra", Borrado: ip(0)},
			{ID: 7, UserID: 8, EmpresaID: i64(1), Nombres: "Al", ApellidoPaterno: "Ma", Borrado: ip(1)},
		},
		AlmacenUsuario: map[int64]*int64{1: nil, 2: i64(0), 4: i64(6), 7: i64(0), 8: i64(1), 9: i64(3), 10: i64(0), 11: nil},
		TiposDocumento: []legado.TipoDocumento{
			{ID: 2, Clave: "1", Borrado: ip(0)},
			{ID: 6, Clave: "11", Borrado: ip(1)},
			{ID: 12, Clave: "Z", Borrado: ip(0)},
		},
		PrimeraVenta: map[int64]time.Time{1: time.Date(2023, 5, 10, 0, 0, 0, 0, time.UTC)},
	}
}

func excluido(p Plan, tabla, id string) string {
	for _, x := range p.Excluidos {
		if x.Tabla == tabla && x.LegacyID == id {
			return x.Motivo
		}
	}
	return ""
}

func avisos(p Plan, tabla, id string) string {
	var s []string
	for _, a := range p.Avisos {
		if a.Tabla == tabla && a.LegacyID == id {
			s = append(s, a.Nota)
		}
	}
	return strings.Join(s, " | ")
}

func TestNormalizar(t *testing.T) {
	for in, want := range map[string]string{"Áncash": "ANCASH", "  san  josé ": "SAN JOSE", "Ñuñoa": "NUNOA", "HUARAZ": "HUARAZ"} {
		if got := Normalizar(in); got != want {
			t.Errorf("%q → %q, quiere %q", in, got, want)
		}
	}
}

func TestPlanificar_Empresas(t *testing.T) {
	p := Planificar(datosPrueba(), catalogoPrueba(), hoy)
	if len(p.Empresas) != 2 {
		t.Fatalf("empresas = %d", len(p.Empresas))
	}
	for id, motivo := range map[string]string{"2": MotivoBorrado, "3": MotivoRUCInvalido, "5": MotivoUbigeo} {
		if got := excluido(p, TablaEmpresas, id); got != motivo {
			t.Errorf("empresa %s: %q, quiere %q", id, got, motivo)
		}
	}
	e := p.Empresas[0]
	if e.LegacyID != 1 || e.Ubigeo != "020101" || e.Estado != EstadoActiva || e.RazonSocial != "Empreza Prueba 1" ||
		*e.NombreComercial != "Construyendo" || *e.Email != "empresa@mail.com" || e.Organizacion.Nombre != "Empreza Prueba 1" {
		t.Errorf("empresa 1: %+v", e)
	}
	if e.Tasa.Porcentaje != "18.00" || e.Tasa.Nombre != "IGV 18 %" || e.Tasa.VigenteDesde.Format(time.DateOnly) != "2023-05-10" {
		t.Errorf("tasa: %+v", e.Tasa)
	}
	if e.Modulos != (Modulos{Inventario: true, Caja: false, Compras: true, Promociones: true, FacturacionElectronica: true}) {
		t.Errorf("módulos: %+v", e.Modulos)
	}
	if e.Preferencias != (Preferencias{Copias: 2, VistaPrevia: true, Formato: FormatoA4, MFAObligatorioAdmins: false}) {
		t.Errorf("preferencias: %+v", e.Preferencias)
	}
	// Empresa 4: sin usuarios (organización propia), SUSPENDIDA, email inválido,
	// IGV desde... sin ventas ni created_at → fecha de la corrida.
	e4 := p.Empresas[1]
	if e4.LegacyID != 4 || e4.Estado != EstadoSuspendida || e4.Email != nil || e4.Organizacion.LegacyID != 4 || e4.Ubigeo != "050202" {
		t.Errorf("empresa 4: %+v", e4)
	}
	if e4.Tasa.VigenteDesde.Format(time.DateOnly) != "2026-12-19" || !strings.Contains(avisos(p, TablaConfigs, "igv_peru"), "empresa 4") {
		t.Errorf("tasa 4: %+v", e4.Tasa)
	}
	if e4.Modulos.Caja != true || e4.Modulos.FacturacionElectronica || e4.Preferencias.Formato != FormatoTicket || e4.Preferencias.Copias != 1 {
		t.Errorf("config 4 (globales/por defecto): %+v %+v", e4.Modulos, e4.Preferencias)
	}
	if !strings.Contains(avisos(p, TablaEmpresas, "4"), "sin almacenes") {
		t.Errorf("aviso sin almacenes: %q", avisos(p, TablaEmpresas, "4"))
	}
}

func TestPlanificar_Establecimientos(t *testing.T) {
	p := Planificar(datosPrueba(), catalogoPrueba(), hoy)
	ests := p.Empresas[0].Establecimientos
	got := map[int64]EstablecimientoPlan{}
	for _, e := range ests {
		got[e.LegacyID] = e
	}
	if len(ests) != 4 {
		t.Fatalf("establecimientos = %+v", ests)
	}
	s1 := got[1]
	if s1.CodigoSunat != "0000" || s1.Activo || s1.Ubigeo != "020101" || !s1.EsAlmacen || !s1.EsPuntoVenta || s1.Hereda {
		t.Errorf("sede principal: %+v", s1) // R172: 0000 aunque inactiva (borrado = 2, R171)
	}
	if s2 := got[2]; s2.CodigoSunat != "0001" || !s2.Activo || s2.Ubigeo != "050202" || s2.Codigo != "2" {
		t.Errorf("almacén 2: %+v", s2)
	}
	if s6 := got[6]; s6.CodigoSunat != "0002" || s6.Activo || s6.Nombre != "TIENDA 2-6" || s6.Codigo != "ALM-6" {
		t.Errorf("almacén 6 (nombre repetido, sin código, activo NULL): %+v", s6)
	}
	if s7 := got[7]; s7.CodigoSunat != "0003" || s7.Direccion != "Psje. bautista 345" || s7.Ubigeo != "020101" || s7.Hereda || s7.Codigo != "2-7" {
		t.Errorf("almacén 7 (sin dirección ni distrito, código repetido): %+v", s7)
	}
	for id, motivo := range map[string]string{"3": MotivoBorrado, "4": MotivoSinEmpresa, "5": MotivoUbigeo, "8": MotivoEmpresaNoMigrada} {
		if g := excluido(p, TablaAlmacenes, id); g != motivo {
			t.Errorf("almacén %s: %q, quiere %q", id, g, motivo)
		}
	}
	if c := p.Conteos[TablaAlmacenes]; c != (Conteo{Leidas: 8, Migradas: 4, Excluidas: 4}) {
		t.Errorf("conteo almacenes: %+v", c)
	}
}

func TestPlanificar_Usuarios(t *testing.T) {
	p := Planificar(datosPrueba(), catalogoPrueba(), hoy)
	us := map[int64]UsuarioPlan{}
	for _, u := range p.Empresas[0].Usuarios {
		us[u.LegacyID] = u
	}
	if len(us) != 5 {
		t.Fatalf("usuarios = %+v", p.Empresas[0].Usuarios)
	}
	o := us[2]
	if o.Nombres != "Ana María" || o.Apellidos != "Paz Soto" || *o.TipoDocumento != "1" || *o.NumeroDocumento != "12345678" ||
		*o.Telefono != "999" || !slices.Equal(o.Roles, []string{"empresa-owner"}) || o.Estado != EstadoActivo || !o.Todos {
		t.Errorf("owner: %+v", o)
	}
	// Usuario 4 + 11 (mismo email): fusionados por identidad, roles de ambos;
	// DNI de 4 dígitos inválido; almacén 6 asignado.
	v := us[4]
	if !slices.Equal(v.Roles, []string{"reportes-lectura", "vendedor"}) || v.TipoDocumento != nil || v.Todos || !slices.Equal(v.Establecimientos, []int64{6}) {
		t.Errorf("vendedor: %+v", v)
	}
	if c := us[7]; c.TipoDocumento != nil || !strings.Contains(avisos(p, TablaUsuarios, "7"), "repetido") {
		t.Errorf("cajero (DNI repetido): %+v %q", c, avisos(p, TablaUsuarios, "7"))
	}
	if a := us[8]; a.Nombres != "alm" || !slices.Equal(a.Establecimientos, []int64{1}) || a.Todos {
		t.Errorf("almacenero (perfil borrado, almacén 1): %+v", a)
	}
	if i := us[9]; i.Estado != EstadoInactivo || i.Todos || len(i.Establecimientos) != 0 ||
		!strings.Contains(avisos(p, TablaUsuarios, "9"), "almacen_id 3 no migrado") {
		t.Errorf("inactivo (almacén borrado): %+v", i)
	}
	for id, motivo := range map[string]string{"1": "platform-admin (sin empresa)", "10": "excluido en identidad: borrado = 1",
		"11": "fusionado por email con el usuario 4 (identidad)"} {
		if g := excluido(p, TablaUsuarios, id); g != motivo {
			t.Errorf("users %s: %q, quiere %q", id, g, motivo)
		}
	}
	for id, motivo := range map[string]string{"1": MotivoSinEmpresa, "5": "usuario excluido en identidad: borrado = 1",
		"6": MotivoPerfilRepetido, "7": MotivoBorrado} {
		if g := excluido(p, TablaPerfiles, id); g != motivo {
			t.Errorf("datos_users %s: %q, quiere %q", id, g, motivo)
		}
	}
	if c := p.Conteos[TablaPerfiles]; c != (Conteo{Leidas: 7, Migradas: 3, Excluidas: 4}) {
		t.Errorf("conteo perfiles: %+v", c)
	}
	if c := p.Conteos[TablaUsuarios]; c != (Conteo{Leidas: 8, Migradas: 5, Excluidas: 3}) {
		t.Errorf("conteo users: %+v", c)
	}
}

func TestPlanificar_ConfigsYTipos(t *testing.T) {
	p := Planificar(datosPrueba(), catalogoPrueba(), hoy)
	for id, motivo := range map[string]string{"change_pen_usd@0": MotivoNoSeMigra, "impresora_tikets@1": MotivoNoSeMigra, "url_consulta_cpe@1": MotivoNoSeMigra} {
		if g := excluido(p, TablaConfigs, id); g != motivo {
			t.Errorf("config %s: %q", id, g)
		}
	}
	if c := p.Conteos[TablaConfigs]; c != (Conteo{Leidas: 8, Migradas: 5, Excluidas: 3}) {
		t.Errorf("conteo configs: %+v", c)
	}
	if excluido(p, TablaTiposDocumento, "6") != MotivoBorrado || excluido(p, TablaTiposDocumento, "12") != MotivoSinCodigoSUNAT {
		t.Errorf("tipos: %+v", p.Excluidos)
	}
	// Toda exclusión lleva motivo y cada conteo cuadra con las listadas.
	porTabla := map[string]int{}
	for _, x := range p.Excluidos {
		if x.Motivo == "" {
			t.Errorf("sin motivo: %+v", x)
		}
		porTabla[x.Tabla]++
	}
	for tabla, c := range p.Conteos {
		if c.Leidas != c.Migradas+c.Excluidas || porTabla[tabla] != c.Excluidas {
			t.Errorf("%s: %+v, listadas %d", tabla, c, porTabla[tabla])
		}
	}
}

func TestPlanificar_Determinista(t *testing.T) {
	a := Planificar(datosPrueba(), catalogoPrueba(), hoy)
	for range 20 {
		b := Planificar(datosPrueba(), catalogoPrueba(), hoy)
		if !slices.Equal(a.Avisos, b.Avisos) || !slices.Equal(a.Excluidos, b.Excluidos) {
			t.Fatal("el plan cambia entre corridas")
		}
	}
}

func TestPorcentaje(t *testing.T) {
	for in, want := range map[string]string{"18": "18.00", "10.5": "10.50", "18,00": "18.00", "150": "", "0": "", "x": "", "18.123": ""} {
		got, ok := porcentaje(in)
		if got != want || ok != (want != "") {
			t.Errorf("%q → %q %v", in, got, ok)
		}
	}
	d := datosPrueba()
	d.Configs = append(d.Configs, legado.Config{Clave: "igv_peru", Valor: "10.5", EmpresaID: 1, Borrado: ip(0)})
	p := Planificar(d, catalogoPrueba(), hoy)
	if tz := p.Empresas[0].Tasa; tz.Porcentaje != "10.50" || tz.Nombre != "IGV 10.5 %" {
		t.Errorf("IGV del tenant pisa al global: %+v", tz)
	}
	d.Configs[len(d.Configs)-1].Valor = "150"
	if tz := Planificar(d, catalogoPrueba(), hoy).Empresas[0].Tasa; tz.Porcentaje != PorcentajeIGV {
		t.Errorf("IGV inválido → 18: %+v", tz)
	}
}

func TestUnicoYTruncar(t *testing.T) {
	if truncar("ñandú", 3) != "ñan" || truncar("ab", 0) != "" {
		t.Error("truncar")
	}
	var notas []string
	usados := map[int64]map[string]bool{}
	_ = unico(usados, 1, "Uno", 1, 5, "código", func(f string, a ...any) { notas = append(notas, f) })
	if got := unico(usados, 1, "UNO", 22, 5, "código", func(f string, a ...any) { notas = append(notas, f) }); got != "UN-22" || len(notas) != 1 {
		t.Errorf("unico: %q %v", got, notas)
	}
	if siguiente, _ := siguienteLibre(map[string]bool{"0000": true, "0001": true, "0003": true}); siguiente != "0002" {
		t.Errorf("siguienteLibre: %s", siguiente)
	}
}
