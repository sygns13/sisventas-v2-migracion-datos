package precios

import (
	"context"
	"fmt"
	"io"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// TablasTenant: lo que borra Vaciar, hijas primero. Las réplicas de Catálogo y
// Organización y el inbox que las protege se conservan: no son de la migración.
var TablasTenant = []string{"items_lista", "lista_establecimientos", "listas_precios", "promocion_establecimientos", "promociones",
	"politica_descuento", "idempotencia", "outbox"}

// TenantMigrado: un tenant con listas cargadas por este módulo.
type TenantMigrado struct {
	TenantID    uuid.UUID `json:"tenant_id"`
	Migradas    int64     `json:"listas_migradas"`
	Propias     int64     `json:"listas_creadas_en_v2"` // también se borran
	Promociones int64     `json:"promociones"`          // también se borran
	Filas       int64     `json:"filas_borradas"`
}

// Vaciar borra TODAS las listas, promociones y topes de descuento de los
// tenants con listas migradas (legacy_ref no nulo), todos o solo uno; los
// demás no se tocan. Sin ejecutar solo los lista. pool: rol _owner (único con
// DELETE en listas_precios); lista por la política lectura_owner y borra cada
// tenant en su transacción con app.tenant_id (FORCE RLS). Uso: recargar tras
// task test:integracion, que cambia los tenant_id del IdP (R499).
func Vaciar(ctx context.Context, pool *pgxpool.Pool, solo uuid.UUID, ejecutar bool) ([]TenantMigrado, error) {
	rows, err := pool.Query(ctx, `SELECT l.tenant_id, count(l.legacy_ref), count(*) - count(l.legacy_ref),
       (SELECT count(*) FROM promociones p WHERE p.tenant_id = l.tenant_id)
FROM listas_precios l
WHERE $1::uuid IS NULL OR l.tenant_id = $1::uuid
GROUP BY l.tenant_id HAVING count(l.legacy_ref) > 0 ORDER BY l.tenant_id`, uuid.NullUUID{UUID: solo, Valid: solo != uuid.Nil})
	if err != nil {
		return nil, fmt.Errorf("listar tenants migrados: %w", err)
	}
	ts, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (TenantMigrado, error) {
		var t TenantMigrado
		return t, r.Scan(&t.TenantID, &t.Migradas, &t.Propias, &t.Promociones)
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
		e.f("tenant %s  listas migradas %d, creadas en la v2 %d, promociones %d", t.TenantID, t.Migradas, t.Propias, t.Promociones)
		if ejecutado {
			e.f(" → %d filas borradas", t.Filas)
		}
		e.f("\n")
	}
	switch {
	case len(ts) == 0:
		e.f("No hay tenants migrados en la BD precios.\n")
	case ejecutado:
		e.f("%d tenants vaciados en la BD precios.\n", len(ts))
	default:
		e.f("Sin --si: no se borró nada (repita con -- --si para borrar TODAS las listas, promociones y topes de esos tenants).\n")
	}
	return e.err
}
