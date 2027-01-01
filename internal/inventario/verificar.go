package inventario

import (
	"context"
	"fmt"
	"math/big"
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
	filas       filas
	Estado      string // de estado_tenant; "" = Inventario no conoce la empresa
	Snapshots   int    // páginas de InventarioSnapshot desde la carga
	SinPublicar int    // de esas, sin publicar todavía (relay)
}

// Estado lee el tenant con RLS (solo SELECT).
func (d *Destino) Estado(ctx context.Context, tid uuid.UUID) (EstadoTenant, error) {
	var st EstadoTenant
	err := datos.InTenantTx(tenant.With(ctx, tid), d.Pool, func(tx pgx.Tx) error {
		st = EstadoTenant{}
		var err error
		if st.filas, err = leerFilas(ctx, tx); err != nil {
			return err
		}
		if err := tx.QueryRow(ctx, `SELECT coalesce((SELECT estado FROM estado_tenant), '')`).Scan(&st.Estado); err != nil {
			return err
		}
		// Ninguna existencia es anterior a la carga.
		return tx.QueryRow(ctx, `SELECT count(*), count(*) FILTER (WHERE publicado_en IS NULL) FROM outbox
WHERE tipo = $1 AND creado_en >= coalesce((SELECT min(actualizado_en) FROM existencias), '-infinity')`, TipoSnapshot).Scan(&st.Snapshots, &st.SinPublicar)
	})
	return st, err
}

// Nombres de los chequeos (design §8, "Verificación").
const (
	ChequeoMapeo       = "mapeo de unidades SUNAT revisado y al día"
	ChequeoBloqueos    = "sin bloqueos por empresa (lotes que suman más que el stock, P-INV-07)"
	ChequeoConteos     = "conteos (legado = migradas + excluidas)"
	ChequeoExclusiones = "exclusiones con motivo"
	ChequeoFisico      = "físico migrado = stock del legado por producto y almacén"
	ChequeoNegativos   = "ninguna existencia negativa"
	ChequeoLotes       = "suma de los lotes activos = físico, en productos con lotes"
	ChequeoKardex      = "suma de los movimientos = físico"
	ChequeoContenido   = "cada fila de la v2 igual al legado transformado"
	ChequeoSnapshots   = "tenant ACTIVO e InventarioSnapshot posterior a la carga"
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
func Verificar(ctx context.Context, idp IdP, origen Mapeador, bd Lector, p Plan) (Verificacion, error) {
	v := Verificacion{OK: true}
	for _, n := range []string{ChequeoMapeo, ChequeoBloqueos, ChequeoConteos, ChequeoExclusiones, ChequeoFisico, ChequeoNegativos, ChequeoLotes,
		ChequeoKardex, ChequeoContenido, ChequeoSnapshots} {
		v.Chequeos = append(v.Chequeos, Chequeo{Nombre: n, OK: true, Detalle: []string{}})
	}
	for _, b := range p.Bloqueos {
		v.anotar(ChequeoMapeo, false, "%s", b)
	}
	excluidas := 0
	for _, t := range Tablas {
		c := p.Conteos[t]
		excluidas += c.Excluidas
		v.anotar(ChequeoConteos, c.Leidas == c.Migradas+c.Excluidas, "%s: legado %d = %d migradas + %d excluidas", t, c.Leidas, c.Migradas, c.Excluidas)
	}
	for _, x := range p.Excluidos {
		if x.Motivo == "" {
			v.anotar(ChequeoExclusiones, false, "%s %d sin motivo", x.Tabla, x.LegacyID)
		}
	}
	v.anotar(ChequeoExclusiones, len(p.Excluidos) == excluidas, "%d filas excluidas, %d listadas", excluidas, len(p.Excluidos))

	for _, e := range p.Empresas {
		nombre := fmt.Sprintf("empresa %d", e.LegacyID)
		for _, b := range e.Bloqueos {
			v.anotar(ChequeoBloqueos, false, "%s: %s", nombre, b)
		}
		tid, ids, err := ubicar(ctx, idp, origen, e.LegacyID)
		if err != nil {
			return Verificacion{}, fmt.Errorf("%s: %w", nombre, err)
		}
		st, err := bd.Estado(ctx, tid)
		if err != nil {
			return Verificacion{}, fmt.Errorf("%s: %w", nombre, err)
		}
		v.saldos(nombre, e, ids, st.filas)
		difs := e.filas(tid, ids).diferencias(st.filas)
		for _, d := range difs {
			v.anotar(ChequeoContenido, false, "%s: %s", nombre, d)
		}
		if f := st.filas; len(difs) == 0 {
			v.anotar(ChequeoContenido, true, "%s: %d existencias, %d lotes, %d documentos, %d movimientos y %d costos sin diferencias", nombre,
				len(f.existencias), len(f.lotes), len(f.documentos), len(f.movimientos), len(f.costos))
		}
		v.anotar(ChequeoSnapshots, st.Estado == "ACTIVO" && st.Snapshots > 0, "%s: %s, %d páginas encoladas (%d sin publicar por el relay)", nombre,
			st.Estado, st.Snapshots, st.SinPublicar)
	}
	return v, nil
}

// saldos: los tres primeros puntos de design §8 y el kardex, contra la BD.
func (v *Verificacion) saldos(nombre string, e EmpresaPlan, ids IDs, f filas) {
	lotes, kardex := map[claveV2]*big.Rat{}, map[claveV2]*big.Rat{}
	for _, l := range f.lotes {
		if k := (claveV2{l.Producto, l.Establecimiento}); l.Activo {
			lotes[k] = suma(lotes[k], rat(l.Fisico))
		}
	}
	for _, m := range f.movimientos {
		k := claveV2{m.Producto, m.Establecimiento}
		kardex[k] = suma(kardex[k], rat(m.Cantidad))
	}
	legado, total, conLotes := new(big.Rat), new(big.Rat), 0
	for _, x := range e.Existencias {
		k := claveV2{ids.Productos[x.ProductoID], ids.Establecimientos[x.AlmacenID]}
		donde := fmt.Sprintf("%s: producto %d, almacén %d", nombre, x.ProductoID, x.AlmacenID)
		quiere := rat(x.StockLegado)
		if quiere.Sign() < 0 {
			v.anotar(ChequeoFisico, true, "%s: stock %s en el legado, migrado en 0", donde, x.StockLegado)
			quiere = new(big.Rat)
		}
		hay, ok := f.existencias[k]
		fisico := rat(hay.Fisico)
		legado.Add(legado, quiere)
		total.Add(total, fisico)
		if !ok || fisico.Cmp(quiere) != 0 {
			v.anotar(ChequeoFisico, false, "%s: físico %q, stock %s", donde, hay.Fisico, x.StockLegado)
		}
		if s := suma(lotes[k], new(big.Rat)); x.ControlaLotes {
			conLotes++
			if s.Cmp(fisico) != 0 {
				v.anotar(ChequeoLotes, false, "%s: los lotes suman %s y el físico es %s", donde, texto(s), texto(fisico))
			}
		}
		if s := suma(kardex[k], new(big.Rat)); s.Cmp(fisico) != 0 {
			v.anotar(ChequeoKardex, false, "%s: el kardex suma %s y el físico es %s", donde, texto(s), texto(fisico))
		}
	}
	negativas := 0
	for _, x := range f.existencias {
		if rat(x.Fisico).Sign() < 0 {
			negativas++
		}
	}
	v.anotar(ChequeoFisico, true, "%s: %d existencias; legado %s, v2 %s", nombre, len(e.Existencias), texto(legado), texto(total))
	v.anotar(ChequeoNegativos, negativas == 0, "%s: %d de %d", nombre, negativas, len(f.existencias))
	v.anotar(ChequeoLotes, true, "%s: %d existencias con lotes", nombre, conLotes)
	v.anotar(ChequeoKardex, true, "%s: %d movimientos", nombre, len(f.movimientos))
}
