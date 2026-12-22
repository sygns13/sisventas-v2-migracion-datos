package catalogo

import (
	"context"
	"fmt"
	"io"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// TablasTenant: lo que borra Vaciar, hijas primero. Las réplicas de
// Organización (modulos_tenant, tasas_tenant*) y el inbox que las protege se
// conservan: no son de la migración y solo vuelven con `task organizacion`.
var TablasTenant = []string{"producto_unidades", "productos", "unidades_medida", "presentaciones", "marcas", "categorias",
	"auditoria_catalogo", "idempotencia", "outbox"}

// TenantMigrado: un tenant con maestros cargados por este módulo.
type TenantMigrado struct {
	TenantID uuid.UUID `json:"tenant_id"`
	Migradas int64     `json:"maestros_migrados"`
	Propias  int64     `json:"maestros_creados_en_v2"` // también se borran
	Filas    int64     `json:"filas_borradas"`
}

// Vaciar borra el catálogo COMPLETO de los tenants con filas migradas
// (legacy_id no nulo), todos o solo uno; los demás no se tocan. Sin ejecutar
// solo los lista. pool: rol _owner (único con DELETE en auditoria_catalogo);
// lista por la política lectura_owner y borra cada tenant en su transacción
// con app.tenant_id (FORCE RLS). Uso: recargar tras task test:integracion,
// que cambia los tenant_id del IdP (R364).
func Vaciar(ctx context.Context, pool *pgxpool.Pool, solo uuid.UUID, ejecutar bool) ([]TenantMigrado, error) {
	rows, err := pool.Query(ctx, `SELECT tenant_id, count(legacy_id), count(*) - count(legacy_id) FROM (
    SELECT tenant_id, legacy_id FROM categorias UNION ALL SELECT tenant_id, legacy_id FROM marcas
    UNION ALL SELECT tenant_id, legacy_id FROM presentaciones UNION ALL SELECT tenant_id, legacy_id FROM unidades_medida) m
WHERE $1::uuid IS NULL OR tenant_id = $1::uuid
GROUP BY tenant_id HAVING count(legacy_id) > 0 ORDER BY tenant_id`, uuid.NullUUID{UUID: solo, Valid: solo != uuid.Nil})
	if err != nil {
		return nil, fmt.Errorf("listar tenants migrados: %w", err)
	}
	ts, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (TenantMigrado, error) {
		var t TenantMigrado
		return t, r.Scan(&t.TenantID, &t.Migradas, &t.Propias)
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
		e.f("tenant %s  maestros migrados %d, creados en la v2 %d", t.TenantID, t.Migradas, t.Propias)
		if ejecutado {
			e.f(" → %d filas borradas", t.Filas)
		}
		e.f("\n")
	}
	switch {
	case len(ts) == 0:
		e.f("No hay tenants migrados en la BD catalogo.\n")
	case ejecutado:
		e.f("%d tenants vaciados en la BD catalogo.\n", len(ts))
	default:
		e.f("Sin --si: no se borró nada (repita con -- --si para borrar TODO el catálogo de esos tenants).\n")
	}
	return e.err
}
