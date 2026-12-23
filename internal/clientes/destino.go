package clientes

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sygns13/sisventas-v2-libs-go/datos"
	"github.com/sygns13/sisventas-v2-libs-go/peru"
	"github.com/sygns13/sisventas-v2-libs-go/tenant"
)

const (
	// ActorMigracion: creado_por y actualizado_por de lo que escribe la carga.
	ActorMigracion = "svc-migracion"
	// TipoSnapshot: evento que encola el servicio (design §4).
	TipoSnapshot = "pe.sisventas.clientes.ClientesSnapshot.v1"
)

// Destino: la BD de Clientes con el rol de la app (sin BYPASSRLS): cada tenant
// se carga en su transacción con app.tenant_id fijado (ADR-017 punto 3,
// ADR-005).
type Destino struct{ Pool *pgxpool.Pool }

// Catalogo lee el catálogo SUNAT 06 activo de la BD destino.
func (d *Destino) Catalogo(ctx context.Context) (Catalogo, error) {
	rows, err := d.Pool.Query(ctx, `SELECT codigo, longitud_min, longitud_max, solo_digitos FROM tipos_documento_identidad WHERE activo`)
	if err != nil {
		return nil, fmt.Errorf("catálogo SUNAT 06: %w", err)
	}
	tipos, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (peru.Tipo, error) {
		var t peru.Tipo
		return t, r.Scan(&t.Codigo, &t.LongitudMin, &t.LongitudMax, &t.SoloDigitos)
	})
	if err != nil {
		return nil, fmt.Errorf("catálogo SUNAT 06: %w", err)
	}
	if len(tipos) == 0 {
		return nil, errors.New("catálogo SUNAT 06 vacío: ¿la BD de clientes está migrada?")
	}
	c := Catalogo{}
	for _, t := range tipos {
		c[t.Codigo] = t
	}
	return c, nil
}

// fila de la BD. Datos son las columnas que vienen del legado; el resto
// (crédito, condición, ubigeo, nombre comercial) no se compara ni se pisa.
type fila struct {
	id       uuid.UUID
	version  int
	legacyID *int64
	varios   bool
	datos    datosCliente
	sinCola  bool // RUC nunca consultado y sin consulta pendiente
}

type datosCliente struct {
	Tipo, Numero, Nombre, Direccion, Telefono string
	Correos                                   []string
	Activo                                    bool
}

func (a datosCliente) igual(b datosCliente) bool {
	return a.Tipo == b.Tipo && a.Numero == b.Numero && a.Nombre == b.Nombre && a.Direccion == b.Direccion &&
		a.Telefono == b.Telefono && a.Activo == b.Activo && slices.Equal(a.Correos, b.Correos)
}

func (c ClientePlan) datos() datosCliente {
	return datosCliente{Tipo: c.TipoDocumento, Numero: c.Numero, Nombre: c.Nombre, Direccion: c.Direccion, Telefono: c.Telefono,
		Correos: c.Correos, Activo: c.Activo}
}

// leer todas las filas del tenant; con bloquear, hasta el fin de la
// transacción (el trabajador de la condición SUNAT también las modifica).
func leer(ctx context.Context, tx pgx.Tx, bloquear bool) ([]fila, error) {
	q := `SELECT id, version, legacy_id, es_clientes_varios, tipo_documento, numero_documento, nombre, coalesce(direccion, ''),
       coalesce(telefono, ''), correos, activo,
       tipo_documento = '6' AND condicion_consultada_en IS NULL AND condicion_consultar_en IS NULL
FROM clientes ORDER BY id`
	if bloquear {
		q += " FOR UPDATE"
	}
	rows, err := tx.Query(ctx, q)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (fila, error) {
		var f fila
		return f, r.Scan(&f.id, &f.version, &f.legacyID, &f.varios, &f.datos.Tipo, &f.datos.Numero, &f.datos.Nombre, &f.datos.Direccion,
			&f.datos.Telefono, &f.datos.Correos, &f.datos.Activo, &f.sinCola)
	})
}

// Cambios: escrituras en la BD (0 en una reejecución sin cambios).
type Cambios struct {
	Creados         int `json:"creados"`
	Actualizados    int `json:"actualizados"`
	VariosCreados   int `json:"clientes_varios_creados"`
	VariosEnlazados int `json:"clientes_varios_enlazados"` // solo se fija su legacy_id
}

// Total de escrituras.
func (c Cambios) Total() int {
	return c.Creados + c.Actualizados + c.VariosCreados + c.VariosEnlazados
}

func (c *Cambios) sumar(o Cambios) {
	c.Creados += o.Creados
	c.Actualizados += o.Actualizados
	c.VariosCreados += o.VariosCreados
	c.VariosEnlazados += o.VariosEnlazados
}

// CargaEmpresa: resultado de un tenant.
type CargaEmpresa struct {
	Cambios  Cambios
	Clientes map[int64]uuid.UUID // legacy → id v2, incluido el cliente por defecto
	Varios   uuid.UUID
}

// CargarEmpresa aplica el plan de una empresa en una transacción del tenant
// (todo o nada). Idempotente: inserta lo que falta y devuelve lo que difiere a
// los valores del legado (R243). Si un cliente que no es del plan (creado en la
// v2) ya tiene el documento de uno del plan, no carga nada.
func (d *Destino) CargarEmpresa(ctx context.Context, tid uuid.UUID, e EmpresaPlan) (CargaEmpresa, error) {
	var out CargaEmpresa
	err := datos.InTenantTx(tenant.With(ctx, tid), d.Pool, func(tx pgx.Tx) error {
		out = CargaEmpresa{Clientes: map[int64]uuid.UUID{}}
		if err := cargarVarios(ctx, tx, tid, e.VariosLegacyID, &out); err != nil {
			return fmt.Errorf("cliente genérico del tenant: %w", err)
		}
		filas, err := leer(ctx, tx, true)
		if err != nil {
			return fmt.Errorf("leer el tenant: %w", err)
		}
		hay, err := separar(filas, e)
		if err != nil {
			return err
		}
		if err := soltarDocumentos(ctx, tx, hay, e); err != nil {
			return err
		}
		for _, c := range e.Clientes {
			if err := cargarCliente(ctx, tx, tid, c, hay, &out); err != nil {
				return fmt.Errorf("cliente %d: %w", c.LegacyID, err)
			}
		}
		return nil
	})
	return out, err
}

// cargarVarios asegura el "Clientes varios" del tenant (H-CLI-04). Si ya lo
// creó el servicio (EmpresaRegistrada) solo le fija el legacy_id: no es un
// dato publicado, así que no sube la versión.
func cargarVarios(ctx context.Context, tx pgx.Tx, tid uuid.UUID, legacy *int64, out *CargaEmpresa) error {
	id, err := uuid.NewV7()
	if err != nil {
		return err
	}
	tag, err := tx.Exec(ctx, `INSERT INTO clientes (id, tenant_id, tipo_documento, numero_documento, nombre, condicion_sunat,
       es_clientes_varios, legacy_id, creado_por, actualizado_por)
VALUES ($1, $2, $3, $4, $5, 'NO_APLICA', true, $6, $7, $7)
ON CONFLICT (tenant_id) WHERE es_clientes_varios DO NOTHING`, id, tid, VariosTipo, VariosNumero, VariosNombre, legacy, ActorMigracion)
	if err != nil {
		return err
	}
	out.Cambios.VariosCreados = int(tag.RowsAffected())
	if legacy != nil {
		tag, err := tx.Exec(ctx, `UPDATE clientes SET legacy_id = $1 WHERE es_clientes_varios AND legacy_id IS DISTINCT FROM $1`, *legacy)
		if err != nil {
			return err
		}
		out.Cambios.VariosEnlazados = int(tag.RowsAffected())
	}
	if err := tx.QueryRow(ctx, `SELECT id FROM clientes WHERE es_clientes_varios`).Scan(&out.Varios); err != nil {
		return err
	}
	if legacy != nil {
		out.Clientes[*legacy] = out.Varios
	}
	return nil
}

// separar las filas del plan (por legacy_id) de las demás, que no pueden tener
// un documento del plan. El error no lleva el documento (CLI-NF3).
func separar(filas []fila, e EmpresaPlan) (map[int64]fila, error) {
	delPlan, porDocumento := map[int64]bool{}, map[[2]string]int64{}
	for _, c := range e.Clientes {
		delPlan[c.LegacyID] = true
		porDocumento[[2]string{c.TipoDocumento, c.Numero}] = c.LegacyID
	}
	hay := map[int64]fila{}
	var errs []error
	for _, f := range filas {
		if f.legacyID != nil && delPlan[*f.legacyID] {
			hay[*f.legacyID] = f
		} else if l, ok := porDocumento[[2]string{f.datos.Tipo, f.datos.Numero}]; ok {
			errs = append(errs, fmt.Errorf("el documento del cliente %d ya lo tiene en la v2 el cliente %s, que no es de la migración: "+
				"cambie uno de los dos (no se cargó nada de la empresa)", l, f.id))
		}
	}
	return hay, errors.Join(errs...)
}

// soltarDocumentos deja con un número provisional a los clientes que cambian
// de documento: así dos que se lo intercambiaron en la v2 no chocan con
// clientes_documento al volver a los del legado.
func soltarDocumentos(ctx context.Context, tx pgx.Tx, hay map[int64]fila, e EmpresaPlan) error {
	var ids []uuid.UUID
	for _, c := range e.Clientes {
		if f, ok := hay[c.LegacyID]; ok && (f.datos.Tipo != c.TipoDocumento || f.datos.Numero != c.Numero) {
			ids = append(ids, f.id)
		}
	}
	if len(ids) == 0 {
		return nil
	}
	_, err := tx.Exec(ctx, `UPDATE clientes SET numero_documento = 'migracion:' || id WHERE id = ANY($1)`, ids)
	return err
}

func cargarCliente(ctx context.Context, tx pgx.Tx, tid uuid.UUID, c ClientePlan, hay map[int64]fila, out *CargaEmpresa) error {
	quiere := c.datos()
	f, existe := hay[c.LegacyID]
	if existe {
		out.Clientes[c.LegacyID] = f.id
		if f.datos.igual(quiere) {
			return nil
		}
		out.Cambios.Actualizados++
		// Otro documento es otro contribuyente: la condición vuelve a la
		// inicial, como en el servicio (H-CLI-01). El crédito se conserva.
		_, err := tx.Exec(ctx, `UPDATE clientes SET tipo_documento = $2, numero_documento = $3, nombre = $4, direccion = $5, telefono = $6,
       correos = $7, activo = $8, version = version + 1, actualizado_en = now(), actualizado_por = $9,
       condicion_sunat = CASE WHEN $10 THEN `+condicionInicial("$2")+` ELSE condicion_sunat END,
       estado_contribuyente = CASE WHEN $10 THEN NULL ELSE estado_contribuyente END,
       condicion_consultada_en = CASE WHEN $10 THEN NULL ELSE condicion_consultada_en END,
       condicion_fuente = CASE WHEN $10 THEN NULL ELSE condicion_fuente END,
       condicion_consultar_en = CASE WHEN $10 THEN `+consultaInicial("$2")+` ELSE condicion_consultar_en END,
       condicion_intentos = CASE WHEN $10 THEN 0 ELSE condicion_intentos END
WHERE id = $1`, f.id, quiere.Tipo, quiere.Numero, quiere.Nombre, nulo(quiere.Direccion), nulo(quiere.Telefono), quiere.Correos,
			quiere.Activo, ActorMigracion, f.datos.Tipo != quiere.Tipo || f.datos.Numero != quiere.Numero)
		return err
	}
	id, err := uuid.NewV7()
	if err != nil {
		return err
	}
	out.Clientes[c.LegacyID] = id
	out.Cambios.Creados++
	_, err = tx.Exec(ctx, `INSERT INTO clientes (id, tipo_documento, numero_documento, nombre, direccion, telefono, correos, activo,
       creado_por, actualizado_por, tenant_id, legacy_id, condicion_sunat, condicion_consultar_en)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $9, $10, $11, `+condicionInicial("$2")+`, `+consultaInicial("$2")+`)`,
		id, quiere.Tipo, quiere.Numero, quiere.Nombre, nulo(quiere.Direccion), nulo(quiere.Telefono), quiere.Correos, quiere.Activo,
		ActorMigracion, tid, c.LegacyID)
	return err
}

// condicionInicial y consultaInicial (H-CLI-03, design §7): un RUC queda
// DESCONOCIDO y pendiente para el trabajador del servicio; el resto, NO_APLICA.
// tipo es un parámetro de la consulta, nunca un valor.
func condicionInicial(tipo string) string {
	return `CASE WHEN ` + tipo + `::text = '6' THEN 'DESCONOCIDO' ELSE 'NO_APLICA' END`
}

func consultaInicial(tipo string) string {
	return `CASE WHEN ` + tipo + `::text = '6' THEN now() END`
}

func nulo(s string) any {
	if s == "" {
		return nil
	}
	return s
}
