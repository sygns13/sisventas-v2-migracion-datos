# sisventas-v2 / migracion-datos

CLI en Go de la migración de datos del legado (MySQL `sisventas2019`) a la v2 (ADR-017, aceptada). Un módulo por servicio
dueño (`trazabilidad.md` §2). La carga es **solo local** (R18): en producción no se migra nada.

Spec: [`../../.specs/plan-migracion.md`](../../.specs/plan-migracion.md) y la sección "Modelo de datos y migración" del
`design.md` de cada componente. Guía para Claude Code: [`CLAUDE.md`](CLAUDE.md).

## Módulos

| Módulo | Tarea | Qué carga |
|---|---|---|
| `identidad` | `02-identidad` T7 | Usuarios de prueba y empresas → usuarios, organizaciones y grupos `rol-*` de Keycloak |
| `organizacion` | `03-organizacion` T10 | Empresas, almacenes y usuarios → tenants, establecimientos y membresías |
| `catalogo` | `04-catalogo` T8 | Categorías, marcas, presentaciones, unidades de medida (código SUNAT de `mapeos/unidades-sunat.csv`), productos y unidades de venta |
| `clientes` | `05-clientes` T8 | Clientes y "Clientes varios" de cada tenant |
| `precios` | `06-precios-promociones` T9 | Lista de precios "General" y una por almacén con precios propios |
| `inventario` | `07-inventario` T9 | Existencias, lotes, kardex histórico y costos (sin IGV); deja el inventario `ACTIVO` |

## Uso rápido

```powershell
task env                        # .env desde .env.example (claves al azar; ver SV_MIG_CLAVE_PRUEBA)
task mysql:up                   # MySQL de prueba con el snapshot de legado-ref (nunca el MySQL del host)
task identidad -- --dry-run     # informe sin escribir nada
task identidad                  # carga en el IdP del compose; repetible
task organizacion -- --verificar  # después de identidad; exige organizacion levantado
task catalogo -- --verificar    # después de organizacion; exige catalogo levantado
task clientes -- --verificar    # después de organizacion; exige clientes levantado
task precios -- --verificar     # después de organizacion y catalogo; exige precios levantado
task inventario -- --verificar  # después de organizacion y catalogo; exige inventario levantado
task test                       # unitarias
task test:integracion           # MySQL de prueba + Keycloak del compose (recarga los usuarios migrados del IdP)
task test:integracion -- -run TestCatalogo   # solo catalogo; no toca el IdP (igual TestClientes, TestPrecios y TestInventario)
```

Requisitos: `../plataforma` con la identidad levantada (`task -d ../plataforma up:identidad`) y el snapshot de
`../caracterizacion` (`task -d ../caracterizacion legado:snapshot`).
