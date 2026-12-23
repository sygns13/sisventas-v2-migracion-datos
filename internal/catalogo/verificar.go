package catalogo

import (
	"context"
	"fmt"
	"slices"
	"strings"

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
	hay                 estado
	ProductosSinUnaBase []string // código de los que no tienen exactamente una
	UnidadesSinSunat    []string // unidad de medida con un código que no está activo
	BarrasRepetidos     []string // código de barras repetido o igual al código de otro producto
	Snapshots           int      // páginas de CatalogoSnapshot desde el último cambio
	SinPublicar         int      // de esas, sin publicar todavía (relay)
}

// Estado lee el tenant con RLS (solo SELECT). Las tres listas miran todo el
// tenant, no solo lo migrado.
func (d *Destino) Estado(ctx context.Context, tid uuid.UUID) (EstadoTenant, error) {
	var st EstadoTenant
	err := datos.InTenantTx(tenant.With(ctx, tid), d.Pool, func(tx pgx.Tx) error {
		st = EstadoTenant{}
		var err error
		if st.hay, err = leerEstado(ctx, tx); err != nil {
			return err
		}
		for _, q := range []struct {
			dest *[]string
			sql  string
		}{
			{&st.ProductosSinUnaBase, `SELECT p.codigo FROM productos p LEFT JOIN producto_unidades u ON u.producto_id = p.id
GROUP BY p.id, p.codigo HAVING count(*) FILTER (WHERE u.es_base AND u.factor = 1) <> 1 ORDER BY 1`},
			{&st.UnidadesSinSunat, `SELECT m.nombre || ' (' || m.codigo_sunat || ')' FROM unidades_medida m
LEFT JOIN unidades_sunat s ON s.codigo = m.codigo_sunat WHERE s.activo IS NOT TRUE ORDER BY 1`},
			{&st.BarrasRepetidos, `SELECT lower(codigo_barras) FROM producto_unidades WHERE codigo_barras IS NOT NULL
GROUP BY 1 HAVING count(*) > 1
UNION SELECT lower(u.codigo_barras) FROM producto_unidades u JOIN productos p ON lower(p.codigo) = lower(u.codigo_barras)
WHERE p.id <> u.producto_id ORDER BY 1`},
		} {
			rows, err := tx.Query(ctx, q.sql)
			if err != nil {
				return err
			}
			if *q.dest, err = pgx.CollectRows(rows, pgx.RowTo[string]); err != nil {
				return err
			}
		}
		// Las unidades de venta no tienen fecha: cambian junto con su producto.
		return tx.QueryRow(ctx, `WITH ultimo AS (SELECT GREATEST(
    (SELECT max(actualizado_en) FROM categorias), (SELECT max(actualizado_en) FROM marcas),
    (SELECT max(actualizado_en) FROM presentaciones), (SELECT max(actualizado_en) FROM unidades_medida),
    (SELECT max(actualizado_en) FROM productos)) AS t)
SELECT count(*), count(*) FILTER (WHERE o.publicado_en IS NULL)
FROM outbox o, ultimo WHERE o.tipo = $1 AND o.creado_en >= ultimo.t`, TipoSnapshot).Scan(&st.Snapshots, &st.SinPublicar)
	})
	return st, err
}

// Nombres de los chequeos (design §8, "Verificación").
const (
	ChequeoMapeo       = "mapeo de unidades SUNAT revisado y al día"
	ChequeoConteos     = "conteos por tabla (legado = migradas + solo mapa + excluidas; v2 = migradas)"
	ChequeoExclusiones = "exclusiones con motivo"
	ChequeoContenido   = "cada fila de la v2 igual al legado transformado"
	ChequeoBase        = "cada producto con exactamente una unidad base"
	ChequeoSunat       = "cada unidad de medida con un código activo del catálogo SUNAT 03"
	ChequeoBarras      = "ningún código de barras duplicado"
	ChequeoSnapshots   = "CatalogoSnapshot por tenant (posterior al último cambio)"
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

// Verificar compara el plan con la BD destino (solo lecturas). Un error de
// E/S corta la verificación (no se da por buena).
func Verificar(ctx context.Context, idp IdP, bd Lector, p Plan) (Verificacion, error) {
	v := Verificacion{OK: true}
	for _, n := range []string{ChequeoMapeo, ChequeoConteos, ChequeoExclusiones, ChequeoContenido, ChequeoBase, ChequeoSunat,
		ChequeoBarras, ChequeoSnapshots} {
		v.Chequeos = append(v.Chequeos, Chequeo{Nombre: n, OK: true, Detalle: []string{}})
	}
	for _, b := range p.Bloqueos {
		v.anotar(ChequeoMapeo, false, "%s", b)
	}

	excluidas := map[string]int{}
	for _, x := range p.Excluidos {
		excluidas[x.Tabla]++
		if strings.TrimSpace(x.Motivo) == "" {
			v.anotar(ChequeoExclusiones, false, "%s %d sin motivo", x.Tabla, x.LegacyID)
		}
	}
	tablas := make([]string, 0, len(p.Conteos))
	for t := range p.Conteos {
		tablas = append(tablas, t)
	}
	slices.Sort(tablas)
	for _, t := range tablas {
		c := p.Conteos[t]
		v.anotar(ChequeoConteos, c.Leidas == c.Migradas+c.SoloMapa+c.Excluidas, "%s: legado %d = %d migradas + %d solo mapa + %d excluidas",
			t, c.Leidas, c.Migradas, c.SoloMapa, c.Excluidas)
		if excluidas[t] != c.Excluidas {
			v.anotar(ChequeoExclusiones, false, "%s: %d excluidas pero %d listadas", t, c.Excluidas, excluidas[t])
		}
	}
	v.anotar(ChequeoExclusiones, true, "%d filas excluidas, todas listadas", len(p.Excluidos))

	enV2 := map[string]int{}
	for _, e := range p.Empresas {
		nombre := fmt.Sprintf("empresa %d", e.LegacyID)
		tid, err := tenantDe(ctx, idp, e.LegacyID)
		if err != nil {
			return Verificacion{}, fmt.Errorf("%s: %w", nombre, err)
		}
		st, err := bd.Estado(ctx, tid)
		if err != nil {
			return Verificacion{}, fmt.Errorf("%s: %w", nombre, err)
		}
		v.contenido(nombre, e, st.hay, enV2)
		for _, x := range []struct {
			chequeo string
			malos   []string
		}{{ChequeoBase, st.ProductosSinUnaBase}, {ChequeoSunat, st.UnidadesSinSunat}, {ChequeoBarras, st.BarrasRepetidos}} {
			v.anotar(x.chequeo, len(x.malos) == 0, "%s: %d con problemas %v", nombre, len(x.malos), x.malos)
		}
		v.anotar(ChequeoSnapshots, st.Snapshots > 0, "%s: %d páginas encoladas (%d sin publicar por el relay)", nombre, st.Snapshots, st.SinPublicar)
	}
	for _, t := range tablas {
		v.anotar(ChequeoConteos, enV2[t] == p.Conteos[t].Migradas, "v2, filas con legacy_id de %s: %d de %d", t, enV2[t], p.Conteos[t].Migradas)
	}
	return v, nil
}

// contenido compara fila por fila lo planificado con lo cargado.
func (v *Verificacion) contenido(nombre string, e EmpresaPlan, hay estado, enV2 map[string]int) {
	difs := 0
	dif := func(tabla string, id int64, format string, args ...any) {
		difs++
		v.anotar(ChequeoContenido, false, "%s: %s %d %s", nombre, tabla, id, fmt.Sprintf(format, args...))
	}
	maestros := func(tabla string, t tablaMaestro, ms []MaestroPlan) map[int64]uuid.UUID {
		ids, filas := map[int64]uuid.UUID{}, hay.maestros[t.nombre]
		enV2[tabla] += len(filas)
		for _, m := range ms {
			a, ok := filas[m.LegacyID]
			ids[m.LegacyID] = a.id
			if quiere := (maestroFila{Nombre: m.Nombre, Activo: m.Activo}); !ok || a.fila != quiere {
				dif(tabla, m.LegacyID, "en la BD (existe: %v) %+v, se esperaba %+v", ok, a.fila, quiere)
			}
		}
		return ids
	}
	categorias := maestros(TablaCategorias, tablaCategorias, e.Categorias)
	marcas := maestros(TablaMarcas, tablaMarcas, e.Marcas)
	presentaciones := maestros(TablaPresentaciones, tablaPresentaciones, e.Presentaciones)
	unidades := map[int64]uuid.UUID{}
	enV2[TablaUnidades] += len(hay.unidades)
	for _, u := range e.Unidades {
		a, ok := hay.unidades[u.LegacyID]
		unidades[u.LegacyID] = a.id
		if quiere := u.fila(); !ok || a.fila != quiere {
			dif(TablaUnidades, u.LegacyID, "en la BD (existe: %v) %+v, se esperaba %+v", ok, a.fila, quiere)
		}
	}
	ventas := map[int64]ventaActual{}
	for _, x := range hay.ventas {
		if x.legacyID != nil {
			ventas[*x.legacyID] = x
		}
	}
	enV2[TablaProductos] += len(hay.productos)
	enV2[TablaDetalles] += len(ventas)
	for _, p := range e.Productos {
		a, ok := hay.productos[p.LegacyID]
		if quiere := p.fila(categorias, marcas, presentaciones); !ok || a.fila != quiere {
			dif(TablaProductos, p.LegacyID, "en la BD (existe: %v) %+v, se esperaba %+v", ok, a.fila, quiere)
		}
		for _, u := range p.Unidades {
			x, ok := ventas[u.LegacyID]
			if quiere := u.fila(unidades); !ok || x.fila != quiere || x.productoID != a.id {
				dif(TablaDetalles, u.LegacyID, "en la BD (existe: %v) %+v, se esperaba %+v", ok, x.fila, quiere)
			}
		}
	}
	if difs == 0 {
		v.anotar(ChequeoContenido, true, "%s: sin diferencias", nombre)
	}
}
