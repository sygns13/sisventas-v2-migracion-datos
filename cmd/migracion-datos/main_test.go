package main

import (
	"bytes"
	"strings"
	"testing"
)

func TestRun_Argumentos(t *testing.T) {
	var b bytes.Buffer
	if err := run(nil, &b); err == nil {
		t.Error("sin módulo debe fallar")
	}
	if err := run([]string{"otro"}, &b); err == nil {
		t.Error("módulo desconocido debe fallar")
	}
	if err := run([]string{"identidad", "--no-existe"}, &b); err == nil {
		t.Error("flag desconocido debe fallar")
	}
	t.Setenv("SV_MIG_MYSQL_DSN", "")
	if err := run([]string{"identidad", "--dry-run"}, &b); err == nil || !strings.Contains(err.Error(), "SV_MIG_MYSQL_DSN") {
		t.Errorf("sin DSN: %v", err)
	}
	if err := run([]string{"organizacion", "--no-existe"}, &b); err == nil {
		t.Error("organizacion: flag desconocido debe fallar")
	}
	t.Setenv("SV_MIG_PG_DSN", "")
	if err := run([]string{"organizacion", "--dry-run"}, &b); err == nil || !strings.Contains(err.Error(), "SV_MIG_PG_DSN") {
		t.Errorf("organizacion sin DSN de PostgreSQL: %v", err)
	}
	for _, m := range []string{"catalogo", "catalogo-vaciar", "clientes", "clientes-vaciar", "precios", "precios-vaciar", "inventario", "inventario-vaciar"} {
		if err := run([]string{m, "--no-existe"}, &b); err == nil {
			t.Errorf("%s: flag desconocido debe fallar", m)
		}
	}
	if err := run([]string{"catalogo-vaciar", "--tenant", "x"}, &b); err == nil || !strings.Contains(err.Error(), "--tenant") {
		t.Errorf("catalogo-vaciar con tenant inválido: %v", err)
	}
	if err := run([]string{"clientes-vaciar", "--tenant", "x"}, &b); err == nil || !strings.Contains(err.Error(), "--tenant") {
		t.Errorf("clientes-vaciar con tenant inválido: %v", err)
	}
	if err := run([]string{"precios-vaciar", "--tenant", "x"}, &b); err == nil || !strings.Contains(err.Error(), "--tenant") {
		t.Errorf("precios-vaciar con tenant inválido: %v", err)
	}
	if err := run([]string{"inventario-vaciar", "--tenant", "x"}, &b); err == nil || !strings.Contains(err.Error(), "--tenant") {
		t.Errorf("inventario-vaciar con tenant inválido: %v", err)
	}
	t.Setenv("SV_MIG_INV_PG_DSN", "")
	if err := run([]string{"inventario", "--dry-run"}, &b); err == nil || !strings.Contains(err.Error(), "SV_MIG_INV_PG_DSN") {
		t.Errorf("inventario sin DSN de PostgreSQL: %v", err)
	}
	t.Setenv("SV_MIG_PRE_PG_DSN", "")
	if err := run([]string{"precios", "--dry-run"}, &b); err == nil || !strings.Contains(err.Error(), "SV_MIG_PRE_PG_DSN") {
		t.Errorf("precios sin DSN de PostgreSQL: %v", err)
	}
	t.Setenv("SV_MIG_CLI_PG_DSN", "")
	if err := run([]string{"clientes", "--dry-run"}, &b); err == nil || !strings.Contains(err.Error(), "SV_MIG_CLI_PG_DSN") {
		t.Errorf("clientes sin DSN de PostgreSQL: %v", err)
	}
	t.Setenv("SV_MIG_CAT_PG_DSN", "")
	if err := run([]string{"catalogo", "--dry-run"}, &b); err == nil || !strings.Contains(err.Error(), "SV_MIG_CAT_PG_DSN") {
		t.Errorf("catalogo sin DSN de PostgreSQL: %v", err)
	}
	t.Setenv("SV_MIG_PG_DSN", "postgres://x@127.0.0.1:1/x")
	t.Setenv("SV_MIG_MYSQL_DSN", "no es un dsn")
	if err := run([]string{"organizacion", "--dry-run"}, &b); err == nil || !strings.Contains(err.Error(), "SV_MIG_MYSQL_DSN") {
		t.Errorf("organizacion con DSN MySQL inválido: %v", err)
	}
}
