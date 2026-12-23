package clientes

import (
	"bytes"
	"slices"
	"strings"
	"testing"

	"github.com/sygns13/sisventas-v2-libs-go/peru"

	"github.com/sygns13/sisventas-v2-migracion-datos/internal/legado"
)

// catPrueba: como la fila del catálogo 06 de la BD (contratos/catalogos).
var catPrueba = Catalogo{
	"0": {Codigo: "0"},
	"1": {Codigo: "1", LongitudMin: new(8), LongitudMax: new(8), SoloDigitos: true},
	"4": {Codigo: "4", LongitudMax: new(12)},
	"6": {Codigo: "6", LongitudMin: new(11), LongitudMax: new(11), SoloDigitos: true},
	"7": {Codigo: "7", LongitudMax: new(12)},
}

const (
	rucValido = "20100047218" // público (libs-go/peru)
	tDNI      = int64(2)
	tRUC      = int64(4)
	tPartida  = int64(6)
)

func base(cs ...legado.Cliente) legado.DatosClientes {
	return legado.DatosClientes{
		Empresas: []legado.Empresa{{ID: 1, Activo: new(1), Borrado: new(0)}, {ID: 2, Borrado: new(1)}, {ID: 3}},
		TiposDocumento: []legado.TipoDocumento{{ID: 1, Clave: "0"}, {ID: tDNI, Clave: "1"}, {ID: 3, Clave: "4"}, {ID: tRUC, Clave: "6"},
			{ID: 5, Clave: "7"}, {ID: tPartida, Clave: "11", Borrado: new(1)}},
		Clientes: cs,
	}
}

func cli(id int64, tipo int64, doc, nombre string) legado.Cliente {
	return legado.Cliente{ID: id, TipoDocumentoID: &tipo, Documento: doc, Nombre: nombre, EmpresaID: new(int64(1)), Activo: new(1), Borrado: new(0)}
}

func con(c legado.Cliente, f func(*legado.Cliente)) legado.Cliente { f(&c); return c }

func TestPlanificar_Reglas(t *testing.T) {
	defecto := con(cli(33, tDNI, "-", "Cliente Libre"), func(c *legado.Cliente) { c.Activo = new(2) })
	p := Planificar(base(
		cli(1, tDNI, "48951254", "Ana"),
		con(cli(2, tDNI, "48951254", "Repetido borrado"), func(c *legado.Cliente) { c.Borrado = new(1) }),
		con(cli(3, tDNI, "11111111", "x"), func(c *legado.Cliente) { c.EmpresaID = nil }),
		con(cli(4, tDNI, "11111112", "x"), func(c *legado.Cliente) { c.EmpresaID = new(int64(2)) }),
		cli(5, tPartida, "123", "Partida"),
		cli(6, 0, "123", "Tipo 0"),
		cli(7, tDNI, " ", "Sin número"),
		cli(8, tRUC, "65852545332", "RUC malo"),
		cli(9, tRUC, "20 1000 47218", "RUC con espacios"),
		cli(10, 3, "ab123", ""),
		con(cli(11, tDNI, "11111113", "Correos"), func(c *legado.Cliente) { c.Correos = [2]string{"ed3", "A@mail.com"} }),
		con(cli(12, tDNI, "11111114", "Repite correo"), func(c *legado.Cliente) { c.Correos = [2]string{"a@mail.com", "A@MAIL.COM"} }),
		con(cli(13, tDNI, "11111115", "Activo 2 con documento"), func(c *legado.Cliente) { c.Activo = new(2) }),
		con(cli(14, tDNI, "11111116", "Activo NULL"), func(c *legado.Cliente) { c.Activo = nil }),
		cli(15, tDNI, "-", "Guion sin activo 2"),
		con(cli(16, tDNI, "11111117", "Con\tcontrol"), func(c *legado.Cliente) { c.Direccion = "Av. 1\nPiso 2" }),
		con(cli(17, tDNI, "11111118", "borrado = 2"), func(c *legado.Cliente) { c.Borrado = new(2) }),
		defecto,
	), catPrueba)

	if len(p.Empresas) != 2 || p.Empresas[0].LegacyID != 1 || p.Empresas[1].LegacyID != 3 {
		t.Fatalf("empresas = %+v", p.Empresas)
	}
	if p.Conteo != (Conteo{Leidas: 18, Migradas: 12, Excluidas: 6}) {
		t.Errorf("conteo = %+v", p.Conteo)
	}
	e := p.Empresas[0]
	if e.VariosLegacyID == nil || *e.VariosLegacyID != 33 || len(e.Bloqueos) != 0 || p.Empresas[1].VariosLegacyID != nil {
		t.Errorf("varios = %v, bloqueos = %v", e.VariosLegacyID, e.Bloqueos)
	}
	motivos := map[int64]string{}
	for _, x := range p.Excluidos {
		motivos[x.LegacyID] = x.Motivo
	}
	for id, m := range map[int64]string{2: MotivoBorrado, 3: MotivoSinEmpresa, 4: MotivoEmpresaNoMigrada, 5: MotivoTipoDocumento,
		6: MotivoTipoDocumento, 7: MotivoSinDocumento} {
		if motivos[id] != m {
			t.Errorf("cliente %d: motivo %q, quiero %q", id, motivos[id], m)
		}
	}
	plan := map[int64]ClientePlan{}
	for _, c := range e.Clientes {
		plan[c.LegacyID] = c
	}
	for id, quiere := range map[int64]ClientePlan{
		1:  {TipoDocumento: "1", Numero: "48951254", Nombre: "Ana", Activo: true},
		8:  {TipoDocumento: "6", Numero: "65852545332", Nombre: "RUC malo"},
		9:  {TipoDocumento: "6", Numero: rucValido, Nombre: "RUC con espacios", Activo: true},
		10: {TipoDocumento: "4", Numero: "AB123", Nombre: SinNombre},
		11: {TipoDocumento: "1", Numero: "11111113", Nombre: "Correos", Correos: []string{"A@mail.com"}, Activo: true},
		12: {TipoDocumento: "1", Numero: "11111114", Nombre: "Repite correo", Correos: []string{"a@mail.com"}, Activo: true},
		13: {TipoDocumento: "1", Numero: "11111115", Nombre: "Activo 2 con documento"},
		14: {TipoDocumento: "1", Numero: "11111116", Nombre: "Activo NULL"},
		15: {TipoDocumento: "1", Numero: "-", Nombre: "Guion sin activo 2"},
		16: {TipoDocumento: "1", Numero: "11111117", Nombre: "Con control", Direccion: "Av. 1 Piso 2", Activo: true},
		17: {TipoDocumento: "1", Numero: "11111118", Nombre: "borrado = 2", Activo: true},
	} {
		if !plan[id].datos().igual(quiere.datos()) {
			t.Errorf("cliente %d = %+v, quiero %+v", id, plan[id], quiere)
		}
	}
	var invalidos []int64
	for _, x := range p.Invalidos {
		invalidos = append(invalidos, x.LegacyID)
	}
	if !slices.Equal(invalidos, []int64{8, 15}) {
		t.Errorf("inválidos = %v", invalidos)
	}
	avisados := map[int64]int{}
	for _, a := range p.Avisos {
		avisados[a.LegacyID]++
	}
	for id, n := range map[int64]int{1: 0, 8: 0, 9: 1, 10: 2, 11: 1, 12: 1, 13: 1, 14: 1, 16: 2} {
		if avisados[id] != n {
			t.Errorf("cliente %d: %d avisos, quiero %d", id, avisados[id], n)
		}
	}
	var out bytes.Buffer
	if err := EscribirPlan(&out, p); err != nil || !strings.Contains(out.String(), "65852545332") || strings.Contains(out.String(), "BLOQUEO") {
		t.Errorf("informe: %v\n%s", err, out.String())
	}
}

// Un documento repetido (también solo tras normalizarlo) o dos clientes por
// defecto bloquean la empresa, no las demás.
func TestPlanificar_Bloqueos(t *testing.T) {
	defecto := func(id int64) legado.Cliente {
		return con(cli(id, tDNI, "-", "Libre"), func(c *legado.Cliente) { c.Activo = new(2) })
	}
	for nombre, cs := range map[string][]legado.Cliente{
		"documento":   {cli(1, 3, "ab 1", "A"), cli(2, 3, "AB1", "B")},
		"por defecto": {defecto(1), defecto(2)},
	} {
		otra := con(cli(9, 3, "AB1", "Otra empresa"), func(c *legado.Cliente) { c.EmpresaID = new(int64(3)) })
		p := Planificar(base(append(cs, otra)...), catPrueba)
		if len(p.Empresas[0].Bloqueos) != 1 || !strings.Contains(p.Empresas[0].Bloqueos[0], "1 y 2") || len(p.Empresas[1].Bloqueos) != 0 {
			t.Errorf("%s: %+v", nombre, p.Empresas)
		}
		var out bytes.Buffer
		if err := EscribirPlan(&out, p); err != nil || !strings.Contains(out.String(), "BLOQUEO empresa 1") {
			t.Errorf("%s: informe sin el bloqueo (%v)", nombre, err)
		}
	}
}

func TestCorreoValido(t *testing.T) {
	for c, ok := range map[string]bool{"a@b.pe": true, "ed3": false, "Ana <a@b.pe>": false, "a@b.pe, c@d.pe": false, "": false} {
		if correoValido(c) != ok {
			t.Errorf("%q: %v", c, !ok)
		}
	}
	if err := peru.ValidarRUC(rucValido); err != nil {
		t.Fatal(err)
	}
}
