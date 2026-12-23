package clientes

import (
	"context"
	"fmt"
	"slices"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sygns13/sisventas-v2-libs-go/datos"
	"github.com/sygns13/sisventas-v2-libs-go/tenant"
)

// Lector: lectura de un tenant de la BD destino (Destino.Estado).
type Lector interface {
	Estado(ctx context.Context, tid uuid.UUID) (EstadoTenant, error)
}

// EstadoTenant: lo que la verificación lee de un tenant.
type EstadoTenant struct {
	filas       []fila // todas, también las creadas en la v2
	Snapshots   int    // páginas de ClientesSnapshot desde la última escritura de la carga
	SinPublicar int    // de esas, sin publicar todavía (relay)
}

// Estado lee el tenant con RLS (solo SELECT).
func (d *Destino) Estado(ctx context.Context, tid uuid.UUID) (EstadoTenant, error) {
	var st EstadoTenant
	err := datos.InTenantTx(tenant.With(ctx, tid), d.Pool, func(tx pgx.Tx) error {
		st = EstadoTenant{}
		var err error
		if st.filas, err = leer(ctx, tx, false); err != nil {
			return err
		}
		// Los cambios del servicio publican su propio evento: solo cuentan los de la carga.
		return tx.QueryRow(ctx, `SELECT count(*), count(*) FILTER (WHERE publicado_en IS NULL) FROM outbox
WHERE tipo = $1 AND creado_en >= coalesce((SELECT max(actualizado_en) FROM clientes WHERE actualizado_por = $2), '-infinity')`,
			TipoSnapshot, ActorMigracion).Scan(&st.Snapshots, &st.SinPublicar)
	})
	return st, err
}

// Nombres de los chequeos (design §7, "Verificación").
const (
	ChequeoConteos     = "conteos (legado = migradas + excluidas; v2 = migradas)"
	ChequeoExclusiones = "exclusiones con motivo"
	ChequeoContenido   = "cada cliente de la v2 igual al legado transformado"
	ChequeoVarios      = "un solo \"Clientes varios\" por tenant, enlazado al del legado"
	ChequeoDuplicados  = "ningún documento duplicado"
	ChequeoFormato     = "documentos con formato inválido: listados e inactivos"
	ChequeoCondicion   = "cada RUC sin consultar tiene la consulta pendiente"
	ChequeoSnapshots   = "ClientesSnapshot por tenant (posterior a la última carga)"
)

// Chequeo: un criterio con su detalle (las diferencias, si las hay).
type Chequeo struct {
	Nombre  string   `json:"nombre"`
	OK      bool     `json:"ok"`
	Detalle []string `json:"detalle"`
}

// Verificacion: informe de --verificar. OK solo si todos los chequeos lo son.
type Verificacion struct {
	OK       bool      `json:"ok"`
	Chequeos []Chequeo `json:"chequeos"`
}

func (v *Verificacion) anotar(nombre string, ok bool, format string, args ...any) {
	i := slices.IndexFunc(v.Chequeos, func(c Chequeo) bool { return c.Nombre == nombre })
	c := &v.Chequeos[i]
	c.OK = c.OK && ok
	c.Detalle = append(c.Detalle, fmt.Sprintf(format, args...))
	v.OK = v.OK && ok
}

// Verificar compara el plan con la BD destino (solo lecturas). Un error de E/S
// corta la verificación (no se da por buena).
func Verificar(ctx context.Context, idp IdP, bd Lector, p Plan) (Verificacion, error) {
	v := Verificacion{OK: true}
	for _, n := range []string{ChequeoConteos, ChequeoExclusiones, ChequeoContenido, ChequeoVarios, ChequeoDuplicados, ChequeoFormato,
		ChequeoCondicion, ChequeoSnapshots} {
		v.Chequeos = append(v.Chequeos, Chequeo{Nombre: n, OK: true, Detalle: []string{}})
	}
	c := p.Conteo
	v.anotar(ChequeoConteos, c.Leidas == c.Migradas+c.Excluidas, "clientes: legado %d = %d migradas + %d excluidas", c.Leidas, c.Migradas, c.Excluidas)
	for _, x := range p.Excluidos {
		if x.Motivo == "" {
			v.anotar(ChequeoExclusiones, false, "cliente %d sin motivo", x.LegacyID)
		}
	}
	v.anotar(ChequeoExclusiones, len(p.Excluidos) == c.Excluidas, "%d filas excluidas, %d listadas", c.Excluidas, len(p.Excluidos))
	for _, x := range p.Invalidos {
		v.anotar(ChequeoFormato, true, "cliente %d: tipo %s, número %s (%s)", x.LegacyID, x.TipoDocumento, x.Numero, x.Motivo)
	}

	enV2 := 0
	for _, e := range p.Empresas {
		nombre := fmt.Sprintf("empresa %d", e.LegacyID)
		for _, b := range e.Bloqueos {
			v.anotar(ChequeoContenido, false, "%s: no se cargó: %s", nombre, b)
		}
		tid, err := tenantDe(ctx, idp, e.LegacyID)
		if err != nil {
			return Verificacion{}, fmt.Errorf("%s: %w", nombre, err)
		}
		st, err := bd.Estado(ctx, tid)
		if err != nil {
			return Verificacion{}, fmt.Errorf("%s: %w", nombre, err)
		}
		enV2 += v.tenant(nombre, e, st.filas, p.catalogo06)
		v.anotar(ChequeoSnapshots, st.Snapshots > 0, "%s: %d páginas encoladas (%d sin publicar por el relay)", nombre, st.Snapshots, st.SinPublicar)
	}
	v.anotar(ChequeoConteos, enV2 == c.Migradas, "v2, filas con legacy_id: %d de %d", enV2, c.Migradas)
	return v, nil
}

// tenant compara un tenant con su plan y devuelve cuántas filas migradas tiene.
func (v *Verificacion) tenant(nombre string, e EmpresaPlan, filas []fila, cat Catalogo) int {
	hay, vistos := map[int64]fila{}, map[[2]string]bool{}
	varios, repetidos, activosInvalidos, sinCola := 0, 0, 0, 0
	for _, f := range filas {
		if f.legacyID != nil {
			hay[*f.legacyID] = f
		}
		k := [2]string{f.datos.Tipo, f.datos.Numero}
		if vistos[k] {
			repetidos++
		}
		vistos[k] = true
		if f.sinCola {
			sinCola++
		}
		if f.varios {
			varios++
			enlazado := e.VariosLegacyID == nil || f.legacyID != nil && *f.legacyID == *e.VariosLegacyID
			v.anotar(ChequeoVarios, enlazado, "%s: %s (legacy_id del plan %s, en la BD %s)", nombre, f.id, num(e.VariosLegacyID), num(f.legacyID))
		} else if f.datos.Activo && cat.valida(f.datos.Tipo, f.datos.Numero) != nil {
			activosInvalidos++
			v.anotar(ChequeoFormato, false, "%s: %s está activo con un documento inválido", nombre, f.id)
		}
	}
	v.anotar(ChequeoVarios, varios == 1, "%s: %d", nombre, varios)
	v.anotar(ChequeoDuplicados, repetidos == 0, "%s: %d repetidos en %d clientes", nombre, repetidos, len(filas))
	v.anotar(ChequeoFormato, activosInvalidos == 0, "%s: %d activos con documento inválido", nombre, activosInvalidos)
	v.anotar(ChequeoCondicion, sinCola == 0, "%s: %d RUC sin consulta", nombre, sinCola)

	difs := 0
	for _, c := range e.Clientes {
		f, ok := hay[c.LegacyID]
		if quiere := c.datos(); !ok || !f.datos.igual(quiere) {
			difs++
			v.anotar(ChequeoContenido, false, "%s: cliente %d en la BD (existe: %v) %+v, se esperaba %+v", nombre, c.LegacyID, ok, f.datos, quiere)
		}
	}
	if difs == 0 {
		v.anotar(ChequeoContenido, true, "%s: %d clientes sin diferencias", nombre, len(e.Clientes))
	}
	return len(hay)
}

func num(v *int64) string {
	if v == nil {
		return "ninguno"
	}
	return fmt.Sprint(*v)
}
