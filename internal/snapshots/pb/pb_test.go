// Package pb contiene los stubs Go generados del gRPC interno de Organización, Catálogo, Clientes, Precios e Inventario
// (task proto:gen; no editar a mano).
package pb

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"strings"
	"testing"
)

// Los stubs se generaron desde la copia vigente de los protos (proto:gen guarda
// su manifiesto en PROTO.sha256), la copia cumple su manifiesto y, si está el
// repo contratos al lado, es igual al original.
func TestStubsAlDia(t *testing.T) {
	manif, err := os.ReadFile("../../../contratos/proto/MANIFIESTO.sha256")
	if err != nil {
		t.Fatal(err)
	}
	gen, err := os.ReadFile("PROTO.sha256")
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(gen, manif) {
		t.Fatal("stubs gRPC desactualizados respecto de contratos/proto: ejecutar `task proto:gen`")
	}
	campos := strings.Fields(string(manif))
	if len(campos) != 10 { // catalogo, clientes, inventario, organizacion y precios: hash y ruta
		t.Fatalf("manifiesto inesperado: %q", manif)
	}
	for i := 0; i < len(campos); i += 2 {
		t.Run(campos[i+1], func(t *testing.T) { comprobarProto(t, campos[i], campos[i+1]) })
	}
}

func comprobarProto(t *testing.T, hash, ruta string) {
	copia, err := os.ReadFile("../../../contratos/proto/" + ruta)
	if err != nil {
		t.Fatal(err)
	}
	if s := sha256.Sum256(copia); hex.EncodeToString(s[:]) != hash {
		t.Fatal("contratos/proto no cumple su manifiesto")
	}
	orig, err := os.ReadFile("../../../../contratos/proto/" + ruta)
	if os.IsNotExist(err) {
		t.Skip("sin el repo contratos al lado")
	}
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(bytes.ReplaceAll(orig, []byte("\r\n"), []byte("\n")), bytes.ReplaceAll(copia, []byte("\r\n"), []byte("\n"))) {
		t.Fatal("contratos/proto difiere de ../contratos: copiar el proto, actualizar el manifiesto y `task proto:gen`")
	}
}
