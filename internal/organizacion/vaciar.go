package organizacion

import (
	"context"
	"fmt"
	"io"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// TablasTenant: las tablas con tenant_id de la BD organizacion, en orden de borrado (hijas antes que empresas). Igual a la
// limpieza de la e2e de orgctl (R239); altas_empresa no aplica: una empresa migrada no tiene alta de orgctl.
var TablasTenant = []string{"usuario_establecimientos", "usuarios_empresa", "auditoria_configuracion", "tasas_impuesto",
	"modulos_empresa", "preferencias_empresa", "establecimientos", "idempotencia", "inbox", "outbox", "empresas"}

// EmpresaMigrada: una empresa de la BD con legacy_id (cargada por este módulo).
type EmpresaMigrada struct {
	TenantID    uuid.UUID `json:"tenant_id"`
	LegacyID    int64     `json:"legacy_id"`
	RUC         string    `json:"ruc"`
	RazonSocial string    `json:"razon_social"`
	Filas       int64     `json:"filas_borradas"`
}

// Vaciar borra de la BD organizacion las empresas migradas (legacy_id no nulo; las de orgctl no se tocan), todas o solo la
// de legacyID (> 0). Sin ejecutar solo las lista. pool: rol _owner (único con DELETE en auditoria_configuracion); lo
// ve todo en empresas (política lectura_owner) y borra cada tenant en su transacción con app.tenant_id (FORCE RLS). No
// toca el IdP: la siguiente carga reusa la organización con su alias actual.
func Vaciar(ctx context.Context, pool *pgxpool.Pool, legacyID int64, ejecutar bool) ([]EmpresaMigrada, error) {
	filas, err := pool.Query(ctx, `SELECT id, legacy_id, ruc, razon_social FROM empresas
	    WHERE legacy_id IS NOT NULL AND ($1 = 0 OR legacy_id = $1) ORDER BY legacy_id`, legacyID)
	if err != nil {
		return nil, fmt.Errorf("listar empresas migradas: %w", err)
	}
	es, err := pgx.CollectRows(filas, func(r pgx.CollectableRow) (EmpresaMigrada, error) {
		var e EmpresaMigrada
		return e, r.Scan(&e.TenantID, &e.LegacyID, &e.RUC, &e.RazonSocial)
	})
	if err != nil || !ejecutar {
		return es, err
	}
	for i := range es {
		if err := vaciarTenant(ctx, pool, &es[i]); err != nil {
			return es[:i], err
		}
	}
	return es, nil
}

func vaciarTenant(ctx context.Context, pool *pgxpool.Pool, e *EmpresaMigrada) error {
	return pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "SELECT set_config('app.tenant_id', $1, true)", e.TenantID.String()); err != nil {
			return err
		}
		for _, tb := range TablasTenant {
			tag, err := tx.Exec(ctx, "DELETE FROM "+tb+" WHERE tenant_id = $1", e.TenantID)
			if err != nil {
				return fmt.Errorf("empresa %d: borrar %s: %w", e.LegacyID, tb, err)
			}
			e.Filas += tag.RowsAffected()
		}
		return nil
	})
}

// EscribirVaciado: informe de Vaciar.
func EscribirVaciado(w io.Writer, es []EmpresaMigrada, ejecutado bool) error {
	if len(es) == 0 {
		_, err := fmt.Fprintln(w, "No hay empresas migradas en la BD organizacion.")
		return err
	}
	for _, e := range es {
		det := ""
		if ejecutado {
			det = fmt.Sprintf(" → %d filas borradas", e.Filas)
		}
		if _, err := fmt.Fprintf(w, "empresa legacy %d  ruc %s  %s  tenant %s%s\n", e.LegacyID, e.RUC, e.RazonSocial, e.TenantID, det); err != nil {
			return err
		}
	}
	msg := "Sin --si: no se borró nada (repita con -- --si para borrar)."
	if ejecutado {
		msg = fmt.Sprintf("%d empresas borradas de la BD organizacion (el IdP no se toca).", len(es))
	}
	_, err := fmt.Fprintln(w, msg)
	return err
}
