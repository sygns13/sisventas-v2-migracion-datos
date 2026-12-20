package organizacion

import (
	"bytes"
	"strings"
	"testing"
)

func TestInformes(t *testing.T) {
	p := Planificar(datosPrueba(), catalogoPrueba(), hoy)
	var b bytes.Buffer
	if err := EscribirPlan(&b, p); err != nil {
		t.Fatal(err)
	}
	for _, s := range []string{"Organización: 2 empresas", "CONTEOS", "Sede Principal", "0000", "EXCLUIDOS", MotivoUbigeo, "AVISOS", "owner@ejemplo.test"} {
		if !strings.Contains(b.String(), s) {
			t.Errorf("plan sin %q", s)
		}
	}
	b.Reset()
	if err := EscribirResultado(&b, Resultado{}); err != nil || !strings.Contains(b.String(), "Sin cambios") {
		t.Errorf("resultado vacío: %q %v", b.String(), err)
	}
	b.Reset()
	r := Resultado{BD: Cambios{EmpresasCreadas: 1}, Fallos: []Fallo{{Que: "empresa 1", Motivo: "x"}}, Avisos: []Aviso{{Tabla: "almacens", LegacyID: "2", Nota: "n"}}}
	if err := EscribirResultado(&b, r); err != nil || strings.Contains(b.String(), "Sin cambios") ||
		!strings.Contains(b.String(), "FALLO empresa 1") || !strings.Contains(b.String(), "AVISO almacens 2") {
		t.Errorf("resultado: %q %v", b.String(), err)
	}
	b.Reset()
	v := Verificacion{OK: false, Chequeos: []Chequeo{{Nombre: ChequeoIGV, OK: false, Detalle: []string{"empresa 1: 0"}}, {Nombre: ChequeoConteos, OK: true}}}
	if err := EscribirVerificacion(&b, v); err != nil || !strings.Contains(b.String(), "[FALLA] "+ChequeoIGV) || !strings.Contains(b.String(), "ROJO") {
		t.Errorf("verificación: %q %v", b.String(), err)
	}
	if (Cambios{TasasCreadas: 1, AsignacionesQuitadas: 2}).Total() != 3 {
		t.Error("Total")
	}
}
