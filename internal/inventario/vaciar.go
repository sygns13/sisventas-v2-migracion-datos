package inventario

import (
	"context"
	"fmt"
	"io"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// TablasTenant: lo que borra Vaciar, hijas primero. Las réplicas, estado_tenant
// y el inbox que las protege se conservan: no son de la migración.
var TablasTenant = []string{"movimientos", "documentos_movimiento", "reserva_lineas", "reservas", "conteo_inicial_lineas", "conteo_inicial",
	"lotes", "existencias", "costos_reposicion", "eventos_omitidos", "idempotencia", "outbox"}

// TenantMigrado: un tenant con inventario cargado por este módulo.
type TenantMigrado struct {
	TenantID uuid.UUID `json:"tenant_id"`
	Migrados int64     `json:"documentos_migrados"`
	Propios  int64     `json:"documentos_creados_en_v2"` // también se borran
	Reservas int64     `json:"reservas"`                 // también se borran
	Filas    int64     `json:"filas_borradas"`
}

// Vaciar borra TODO el inventario (kardex, lotes, existencias, costos,
// reservas) de los tenants migrados, todos o solo uno; los demás no se tocan.
// El tenant vuelve a INICIALIZANDO si su módulo está encendido. Sin ejecutar
// solo los lista. pool: rol _owner (único con DELETE en el kardex): conoce los
// tenants por la política lectura_owner de estado_tenant y trata cada uno en su
// transacción con app.tenant_id (FORCE RLS). Uso: recargar tras un cambio del
// legado o task test:integracion, que cambia los tenant_id del IdP.
func Vaciar(ctx context.Context, pool *pgxpool.Pool, solo uuid.UUID, ejecutar bool) ([]TenantMigrado, error) {
	rows, err := pool.Query(ctx, `SELECT tenant_id FROM estado_tenant WHERE $1::uuid IS NULL OR tenant_id = $1::uuid ORDER BY tenant_id`,
		uuid.NullUUID{UUID: solo, Valid: solo != uuid.Nil})
	if err != nil {
		return nil, fmt.Errorf("listar tenants: %w", err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
	if err != nil {
		return nil, fmt.Errorf("listar tenants: %w", err)
	}
	var ts []TenantMigrado
	for _, id := range ids {
		t := TenantMigrado{TenantID: id}
		if err := vaciarTenant(ctx, pool, &t, ejecutar); err != nil {
			return ts, fmt.Errorf("tenant %s: %w", id, err)
		}
		if t.Migrados > 0 {
			ts = append(ts, t)
		}
	}
	return ts, nil
}

func vaciarTenant(ctx context.Context, pool *pgxpool.Pool, t *TenantMigrado, ejecutar bool) error {
	return pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "SELECT set_config('app.tenant_id', $1, true)", t.TenantID.String()); err != nil {
			return err
		}
		if ejecutar { // el mismo candado que toma primero el servicio
			if _, err := tx.Exec(ctx, "SELECT 1 FROM estado_tenant WHERE tenant_id = $1 FOR UPDATE", t.TenantID); err != nil {
				return err
			}
		}
		if err := tx.QueryRow(ctx, `SELECT count(*) FILTER (WHERE origen = 'LEGADO'), count(*) FILTER (WHERE origen <> 'LEGADO'),
       (SELECT count(*) FROM reservas) FROM documentos_movimiento`).Scan(&t.Migrados, &t.Propios, &t.Reservas); err != nil {
			return err
		}
		if !ejecutar || t.Migrados == 0 {
			return nil
		}
		for _, tb := range TablasTenant {
			tag, err := tx.Exec(ctx, "DELETE FROM "+tb+" WHERE tenant_id = $1", t.TenantID)
			if err != nil {
				return fmt.Errorf("borrar %s: %w", tb, err)
			}
			t.Filas += tag.RowsAffected()
		}
		_, err := tx.Exec(ctx, `UPDATE estado_tenant SET estado = 'INICIALIZANDO', version = version + 1 WHERE tenant_id = $1 AND estado = 'ACTIVO'`, t.TenantID)
		return err
	})
}

// EscribirVaciado: informe de Vaciar.
func EscribirVaciado(w io.Writer, ts []TenantMigrado, ejecutado bool) error {
	e := &escritor{w: w}
	for _, t := range ts {
		e.f("tenant %s  documentos migrados %d, creados en la v2 %d, reservas %d", t.TenantID, t.Migrados, t.Propios, t.Reservas)
		if ejecutado {
			e.f(" → %d filas borradas", t.Filas)
		}
		e.f("\n")
	}
	switch {
	case len(ts) == 0:
		e.f("No hay tenants migrados en la BD inventario.\n")
	case ejecutado:
		e.f("%d tenants vaciados en la BD inventario.\n", len(ts))
	default:
		e.f("Sin --si: no se borró nada (repita con -- --si para borrar TODO el inventario de esos tenants).\n")
	}
	return e.err
}
