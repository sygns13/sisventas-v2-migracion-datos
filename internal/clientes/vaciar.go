package clientes

import (
	"context"
	"fmt"
	"io"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// TablasTenant: lo que borra Vaciar, hijas primero. El inbox se conserva.
var TablasTenant = []string{"auditoria_credito", "clientes", "idempotencia", "outbox"}

// TenantMigrado: un tenant con clientes cargados por este módulo.
type TenantMigrado struct {
	TenantID uuid.UUID `json:"tenant_id"`
	Migrados int64     `json:"clientes_migrados"`
	Propios  int64     `json:"clientes_creados_en_v2"` // también se borran
	Filas    int64     `json:"filas_borradas"`
}

// Vaciar borra TODOS los clientes de los tenants con filas migradas (legacy_id
// no nulo), todos o solo uno; los demás no se tocan. Sin ejecutar solo los
// lista. pool: rol _owner (único con DELETE en auditoria_credito); lista por la
// política lectura_owner y borra cada tenant en su transacción con
// app.tenant_id (FORCE RLS). Uso: recargar tras task test:integracion, que
// cambia los tenant_id del IdP (como R251 y R364).
func Vaciar(ctx context.Context, pool *pgxpool.Pool, solo uuid.UUID, ejecutar bool) ([]TenantMigrado, error) {
	rows, err := pool.Query(ctx, `SELECT tenant_id, count(legacy_id), count(*) - count(legacy_id) FROM clientes
WHERE $1::uuid IS NULL OR tenant_id = $1::uuid
GROUP BY tenant_id HAVING count(legacy_id) > 0 ORDER BY tenant_id`, uuid.NullUUID{UUID: solo, Valid: solo != uuid.Nil})
	if err != nil {
		return nil, fmt.Errorf("listar tenants migrados: %w", err)
	}
	ts, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (TenantMigrado, error) {
		var t TenantMigrado
		return t, r.Scan(&t.TenantID, &t.Migrados, &t.Propios)
	})
	if err != nil || !ejecutar {
		return ts, err
	}
	for i := range ts {
		if err := vaciarTenant(ctx, pool, &ts[i]); err != nil {
			return ts[:i], err
		}
	}
	return ts, nil
}

func vaciarTenant(ctx context.Context, pool *pgxpool.Pool, t *TenantMigrado) error {
	return pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "SELECT set_config('app.tenant_id', $1, true)", t.TenantID.String()); err != nil {
			return err
		}
		for _, tb := range TablasTenant {
			tag, err := tx.Exec(ctx, "DELETE FROM "+tb+" WHERE tenant_id = $1", t.TenantID)
			if err != nil {
				return fmt.Errorf("tenant %s: borrar %s: %w", t.TenantID, tb, err)
			}
			t.Filas += tag.RowsAffected()
		}
		return nil
	})
}

// EscribirVaciado: informe de Vaciar.
func EscribirVaciado(w io.Writer, ts []TenantMigrado, ejecutado bool) error {
	e := &escritor{w: w}
	for _, t := range ts {
		e.f("tenant %s  clientes migrados %d, creados en la v2 %d", t.TenantID, t.Migrados, t.Propios)
		if ejecutado {
			e.f(" → %d filas borradas", t.Filas)
		}
		e.f("\n")
	}
	switch {
	case len(ts) == 0:
		e.f("No hay tenants migrados en la BD clientes.\n")
	case ejecutado:
		e.f("%d tenants vaciados en la BD clientes. \"Clientes varios\" vuelve con `task clientes`.\n", len(ts))
	default:
		e.f("Sin --si: no se borró nada (repita con -- --si para borrar TODOS los clientes de esos tenants).\n")
	}
	return e.err
}
