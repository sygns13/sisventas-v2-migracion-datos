# CLAUDE.md — sisventas-v2/migracion-datos

Guía para Claude Code en este repo. Spec: [`../../.specs/plan-migracion.md`](../../.specs/plan-migracion.md), ADR-017
(herramienta de migración, aceptada) y la sección "Modelo de datos y migración" del `design.md` de cada componente
(`../../.specs/<NN-componente>/`). Estructura de repos: ADR-018 (`../../.specs/adr/`).

## Qué es

CLI ETL en Go (ADR-017): lee el MySQL legado **solo con `SELECT`** y carga cada servicio v2 (un módulo por dueño).
Solo local (R18): en producción no se migra nada.

| Módulo | Tarea | Spec |
|---|---|---|
| `identidad` | `02-identidad` T7 | H-IDN-08, design §6.4 y §7; decisiones R146–R153 (`preguntas.md`) |
| `organizacion` | `03-organizacion` T10 | design §8; R171–R174, R183, R241–R249 (`preguntas.md` §0.33) |
| `catalogo` | `04-catalogo` T8 | design §8; R357–R364 (`preguntas.md` §0.51) |
| `clientes` | `05-clientes` T8 | design §7; R407–R412 (`preguntas.md` §0.59) |
| `precios` | `06-precios-promociones` T9 | design §8; R454, R262, R492–R499 (`preguntas.md` §0.68) |
| `inventario` | `07-inventario` T9 | design §8; R656–R664 (`preguntas.md` §0.90) |

## Comandos

Requiere `../plataforma` (versions.env, `.env` con `SV_IDP_CLIENT_MIGRACION_SECRET` y `SV_IDP_MIGRACION_HABILITADO=true`,
identidad levantada: `task -d ../plataforma up:identidad`) y el snapshot de `../caracterizacion`
(`task -d ../caracterizacion legado:snapshot`, volumen `sv-legado-snapshot`).

- `task env` — `.env` desde `.env.example` (`SV_MIG_MYSQL_*` y `SV_MIG_CLAVE_PRUEBA` al azar; la clave de prueba
  local es `123`, R152: reemplazarla en `.env`).
- `task mysql:up` / `task mysql:down` — MySQL de prueba (`mysql-prueba`) desde el snapshot; datadir tmpfs (cada `up`
  arranca limpio).
- `task identidad -- --dry-run` — informe sin escribir (no se conecta al IdP). `task identidad` — carga real; repetible
  (la 2.ª corrida informa "Sin cambios"). Salida en `salida/` (ignorada por git): `identidad-plan.json`,
  `identidad-resultado.json`, `identidad-mapa.json` (`legacy_user_id → sub`, `legacy_empresa_id → tenant_id`).
- `task organizacion -- --dry-run` — informe (lee el catálogo de la BD `organizacion`, no escribe). `task organizacion
  [-- --verificar]` — carga real (requiere `task identidad` antes y `organizacion` levantado:
  `task -d ../plataforma servicio:up SVC=organizacion`); repetible ("Sin cambios"). `--verificar` termina con el informe
  de §8 (VERDE/ROJO; rojo → sale con 1); con `--dry-run` verifica sin cargar. Salida: `organizacion-plan.json`,
  `-resultado.json`, `-mapa.json` (empresas, establecimientos y usuarios por tenant), `-verificacion.json`.
- `task organizacion:vaciar [-- --si] [-- --empresa ID]` — borra de la BD `organizacion` del stack las empresas migradas
  (`legacy_id` no nulo; las de `orgctl` no), con el rol `_owner` (`SV_MIG_PG_OWNER_DSN`), una transacción por tenant.
  Sin `--si` solo lista. No toca el IdP.
- `task catalogo -- --dry-run` / `task catalogo [-- --verificar]` — mismas opciones que `organizacion` (que va antes, y con
  `catalogo` levantado: `task -d ../plataforma servicio:up SVC=catalogo`). Usa `mapeos/unidades-sunat.csv` (versionado,
  revisado por el usuario): si está incompleto, sin `revisado=si` o el legado cambió, no carga nada (BLOQUEOS). Salida:
  `catalogo-plan.json`, `-resultado.json`, `-mapa.json` (para `06` y `07`; incluye las filas por almacén), `-verificacion.json`.
- `task catalogo:vaciar [-- --si] [-- --tenant UUID]` — borra de la BD `catalogo` del stack el catálogo **completo** de los
  tenants migrados (también lo creado a mano en ellos), con el rol `_owner`. Sin `--si` solo lista. Conserva las réplicas de
  Organización.
- `task clientes -- --dry-run` / `task clientes [-- --verificar]` — mismas opciones; `organizacion` va antes, y `clientes`
  levantado (`task -d ../plataforma up:clientes`). Salida: `clientes-plan.json` (con `documentos_invalidos`), `-resultado.json`,
  `-mapa.json` (para `09` y `10`; `clientes_varios_por_empresa` = cliente de las ventas sin `cliente_id`), `-verificacion.json`.
  Los informes llevan datos personales: solo consola y `salida/`, nunca el log.
- `task clientes:vaciar [-- --si] [-- --tenant UUID]` — borra de la BD `clientes` del stack **todos** los clientes de los tenants
  migrados, con el rol `_owner`. Sin `--si` solo lista.
- `task precios -- --dry-run` / `task precios [-- --verificar]` — mismas opciones; `organizacion` y `catalogo` van antes, y `precios`
  levantado (`task -d ../plataforma up:precios`). `--verificar` además cotiza con el motor real (gRPC `Cotizar`) cada precio
  migrado y las 10 últimas ventas emitidas. Salida: `precios-plan.json` (con `derivados_con_diferencia`, R262), `-resultado.json`,
  `-mapa.json`, `-verificacion.json`.
- `task precios:vaciar [-- --si] [-- --tenant UUID]` — borra de la BD `precios` del stack todas las listas, promociones y topes de
  descuento de los tenants migrados, con el rol `_owner`. Sin `--si` solo lista. Conserva las réplicas.
- `task inventario -- --dry-run` / `task inventario [-- --verificar]` — mismas opciones; `organizacion` y `catalogo` van antes, e `inventario`
  levantado (`task -d ../plataforma up:inventario`), con el módulo encendido. Deja el tenant `ACTIVO` (R593). Una recarga solo compara: si
  cambió el legado o hubo movimientos en la v2, la empresa falla y pide `task inventario:vaciar`. Salida: `inventario-plan.json`,
  `-resultado.json`, `-mapa.json` (lotes, para `08` y `09`; los lotes sin recibir van en el plan con `cantidad_sin_recibir`), `-verificacion.json`.
- `task inventario:vaciar [-- --si] [-- --tenant UUID]` — borra de la BD `inventario` del stack **todo** el inventario de los tenants
  migrados (kardex, lotes, existencias, costos, reservas), con el rol `_owner`; vuelven a `INICIALIZANDO`. Sin `--si` solo lista.
- `task proto:gen` — stubs gRPC (`internal/snapshots/pb`) desde la copia `contratos/proto` (igual a `../contratos`, con
  manifiesto; la prueba de `pb` lo compara).
- `task test` (unitarias; una sola: `task test -- -run TestPlanificar_Reglas ./internal/identidad`), `task test:race`
  (contenedor, con cobertura), `task lint` (golangci-lint en contenedor, incluye `-tags integracion`), `task secretos`.
- `task test:integracion` — reinicia `mysql-prueba`, corre `test/integracion` en el contenedor `pruebas`. **Borra del IdP
  todos los usuarios y organizaciones con `legacy_user_id`/`legacy_empresa_id`** y los vuelve a cargar (los `tenant_id`
  cambian); al final deja los usuarios reales del snapshot y borra lo sintético. `TestOrganizacion` (corre después):
  PostgreSQL de Organización en **Testcontainers** (socket de Docker montado en `pruebas`, `TESTCONTAINERS_HOST_OVERRIDE=
  host.docker.internal`, sin Ryuk; migraciones de `../organizacion/migrations`), datos sintéticos ids 9101+ y la
  organización 9101 del IdP (los borra al final). **Gotcha:** como cambian los `tenant_id`, después `task organizacion`
  contra el stack choca con la empresa cargada antes (`ruc`/`legacy_id` únicos; el fallo lo indica):
  `task organizacion:vaciar -- --si` y repetir; en Catálogo el tenant anterior queda huérfano: `task catalogo:vaciar -- --si`
  y `task catalogo`; lo mismo en Clientes, Precios e Inventario.
- `task test:integracion -- -run TestCatalogo` — solo Catálogo (PostgreSQL en Testcontainers, migraciones de `../catalogo`):
  **no toca el IdP** (tenant de un doble). Reinicia `mysql-prueba`. Igual `-run TestClientes` (migraciones de `../clientes`);
  `-run TestC` corre los dos. `-run TestPrecios`: BD de Organización, Catálogo y Precios (migraciones de `../precios-promociones`, que
  no son goose); el motor es un doble, así que las ventas de muestra solo se cotizan contra el stack.
  `-run TestInventario`: BD de Organización, Catálogo e Inventario (migraciones de `../inventario`).

## Arquitectura

- `cmd/migracion-datos`: `identidad [--dry-run] [--salida DIR] [--timeout 5m]`, `organizacion [--dry-run] [--verificar]
  [--salida DIR] [--timeout 5m]`, `organizacion-vaciar [--si] [--empresa ID]`, `catalogo` (como organizacion, más
  `--mapeo CSV`), `catalogo-vaciar [--si] [--tenant UUID]`, `clientes` y `clientes-vaciar` (como los de catalogo, sin `--mapeo`), `precios` y `precios-vaciar`, `inventario` e `inventario-vaciar` (como los de catalogo). Config por entorno: `SV_MIG_MYSQL_DSN` (se le fuerza `parseTime`),
  `SV_MIG_IDP_ADMIN_URL`, `SV_MIG_CLAVE_PRUEBA`, `SV_IDP_TOKEN_URL|CLIENT_ID|CLIENT_SECRET` (svc-migracion,
  `libs-go/auth.TokenSource` + `auth.Transport`); organizacion: `SV_MIG_PG_DSN` (rol `organizacion_app`),
  `SV_MIG_ORG_GRPC` (`organizacion:9090`); catalogo: `SV_MIG_CAT_PG_DSN` (rol `catalogo_app`), `SV_MIG_CAT_GRPC`
  (`catalogo:9090`); clientes: `SV_MIG_CLI_PG_DSN` (rol `clientes_app`), `SV_MIG_CLI_GRPC` (`clientes:9090`);
  precios: `SV_MIG_PRE_PG_DSN` (rol `precios_app`), `SV_MIG_PRE_GRPC` (`precios:9090`) y los DSN de organizacion y catalogo (ids); inventario: `SV_MIG_INV_PG_DSN` (rol `inventario_app`), `SV_MIG_INV_GRPC` (`inventario:9090`) y esos dos DSN. Log JSON (`obs.NewJSONLogger`) a stderr; informe a stdout.
- `internal/legado`: consultas **fijas** (`ConsultasOrganizacion`, que incluye las de identidad, `ConsultasCatalogo`, `ConsultasClientes`, `ConsultasPrecios` y `ConsultasInventario` las listan todas) y
  `Columnas` (las únicas que se leen; `mysql/init/10-restaurar.sh` da `GRANT SELECT` exactamente sobre ellas). La
  prueba exige un solo `SELECT`, sin `*`, columnas calificadas con el alias de su tabla y listadas. Nunca `password`,
  `remember_token` ni `verification_token` (prueba sobre el texto + usuario MySQL `sv_mig_lectura` con `GRANT SELECT` por columna en la integración: leer otra da el error 1143).
- `internal/identidad`: `Planificar` (puro) → `Plan` (a cargar, excluidos con motivo, duplicados, organizaciones);
  `Cargar` (idempotente, interfaz `IdP`): organización por `legacy_empresa_id` (alias = `tenant_id` UUIDv7 nuevo, R149;
  atributos `ruc`, `mfa_obligatorio_admins=false`), grupos `rol-<rol>` con su rol de `sisventas-api`, usuario por
  `legacy_user_id` (email = username, `emailVerified`, `mfa_requerido=false`, `username_legado`; contraseña
  `SV_MIG_CLAVE_PRUEBA` **solo al crear**, sin `UPDATE_PASSWORD`, R148; va con el hash PBKDF2-SHA512 ya calculado
  (`kcadmin.CredencialHash`, uno por corrida): KC no aplica la política del realm a una credencial importada, así la
  clave puede ser corta sin relajar `length(10)` para el resto de las cuentas, R152), membresía y grupos por empresa (quita los
  `rol-*` que ya no corresponden), `platform-admin`. Un email del IdP sin `legacy_user_id` no se toca (fallo
  `ErrConflictoEmail`). Errores por elemento → `Fallos` (la CLI sale con 1); deadline/cancelación cortan.
- Reglas de mapeo (R146): tipos 1–3 → `platform-admin`; 5–10 → roles de empresa (§6.4); 5–6 sin empresa →
  `platform-admin`; 7–10 sin empresa, 4, 11 y otros → excluidos; `borrado = 1` → excluido; mismo email → un usuario con
  roles por empresa (si mezcla plataforma y empresa → todos excluidos).
- `internal/organizacion`: `Planificar(datos, catálogo, hoy)` (puro; catálogo INEI y SUNAT 06 leídos de la BD destino)
  → `Plan` (empresas con establecimientos, tasa IGV, módulos, preferencias y usuarios; `Excluidos` con motivo, `Avisos`,
  `Conteos`). Usuarios = membresías del plan de identidad (reutiliza `identidad.Planificar`). `Destino` (pgx): una
  transacción por tenant con `app.tenant_id` (RLS), upsert por `legacy_id`, auditoría `svc-migracion`; no toca el
  `codigo_sunat` de un establecimiento ya cargado ni las tasas existentes (R243). `Cargar`: organización
  (`identidad.AsegurarOrganizacion`), 6 grupos `rol-*` (`identidad.AsegurarGruposRol`), `sub` por `legacy_user_id`
  (falta → fallo), BD, y al final `Snapshots.Solicitar` (gRPC). `Verificar`: solo lecturas (BD con RLS + IdP).
- `internal/catalogo`: `LeerMapeo` (CSV) y `Planificar(datos, mapeo, catálogos SUNAT de la BD)` (puro) → `Plan` (`Excluidos`,
  `Avisos`, `Conteos` y `Bloqueos`: no vacío = no se carga). `Destino.CargarEmpresa`: una transacción por tenant (RLS, mismo
  candado que el servicio), upsert por `legacy_id`, auditoría `svc-migracion`; no pisa lo que el legado no tiene (`icbper`,
  `codigo_tasa`, `codigo_producto_sunat`) ni lo creado en la v2; sube la `version` de los productos cuya unidad de medida
  cambió (R328). `tenant_id` del IdP (solo lectura). `Verificar` compara cada fila con el plan. Precios → `06`, costos → `07`.
- `internal/clientes`: `Planificar(datos, catálogo 06 de la BD)` (puro) → `Plan` (`Excluidos`, `Invalidos`, `Avisos`; `Bloqueos` por
  empresa: no vacío = esa empresa no se carga, las demás sí). `Destino.CargarEmpresa`: una transacción por tenant (RLS, filas
  bloqueadas: el trabajador de la condición también las modifica), upsert por `legacy_id`; asegura "Clientes varios" (si ya existe
  solo le fija el `legacy_id`). No pisa crédito, condición, ubigeo ni nombre comercial; si cambia el documento reinicia la
  condición. Un RUC nuevo queda con `condicion_consultar_en = now()`. Un cliente ajeno a la migración con un documento del plan
  → fallo, sin escribir nada de la empresa. Los errores no llevan el documento.
- `internal/precios`: `Planificar(datos, plan de catalogo, hoy)` (puro; hereda sus exclusiones y `Bloqueos`) → `Plan`: por empresa,
  "General" (predeterminada, deriva por factor) y una lista por almacén con precios propios (sin derivar), ventas de muestra y
  derivados que cambian en decimal. `Origen`: ids de las BD de Organización y Catálogo (RLS). `Destino.CargarEmpresa`: una transacción
  por tenant con el candado de listas del servicio; upsert por `legacy_ref` y por lista + unidad; sube `version` solo si cambia. Un
  choque con lo creado en la v2 → fallo, sin escribir nada de la empresa. `Verificar`: BD + `Motor` (`Cotizar`). ICBPER → no se compara.
- `internal/inventario`: `Planificar(datos, plan de catalogo)` (puro; hereda sus exclusiones y `Bloqueos`; además `Bloqueos` por empresa,
  P-INV-07) → `Plan`: existencias, lotes, documentos del kardex (histórico + un `INICIAL` por almacén con stock − historial) y costos sin
  IGV (tasa de `organizacion.TasaIGV`). `filas.go`: las filas que el plan deja en la BD, con ids UUID v5 (tenant + clave del legado); la
  carga las inserta si el tenant está vacío y si no las compara, nunca actualiza (kardex inmutable). `Destino.CargarEmpresa`: particiones
  del kardex antes, luego una transacción por tenant con el candado de `estado_tenant`; módulo apagado o desconocido → fallo. No escribe
  el outbox: el estado viaja en `InventarioSnapshot`. `Verificar`: design §8 + kardex = físico + cada fila igual al plan.
- `internal/snapshots`: cliente gRPC `SolicitarSnapshots` de Organización (`Nuevo`), Catálogo (`NuevoCatalogo`), Clientes (`NuevoClientes`), Precios (`NuevoPrecios`, que además cotiza) e Inventario (`NuevoInventario`) (texto plano en `sv-internal`, token por llamada con
  `auth.CredencialesRPC`); stubs generados en `pb/`.
- `internal/kcadmin`: cliente mínimo de la Admin API (ctx en cada llamada). svc-migracion no lee los roles del realm:
  `platform-admin` sale de `/role-mappings/realm/available` (FGAP solo le deja asignar ese). Grupos sin `id` al crear.
- `compose.migracion.yaml` (siempre `-p sv-migracion`: `../plataforma/.env` define `COMPOSE_PROJECT_NAME`): `mysql-prueba`
  (red `sv-mig` interna; `mysql/init/10-restaurar.sh` carga el snapshot y crea `sv_mig_lectura`), `cli` (imagen
  distroless; `sv-mig` + `sv-internal` → `http://keycloak:8080`, `postgres:5432/{organizacion,catalogo,clientes,precios,inventario}`,
  `{organizacion,catalogo,clientes,precios,inventario}:9090`) y `pruebas` (Go test; además `sv-edge` y
  `auth.<dominio>` → host-gateway con la CA de mkcert para el login real).
- Permisos de svc-migracion en `../identidad` (R147): FGAP v2 compartido con svc-organizacion (`pol-svc-admin-api`) +
  `map-role` sobre `platform-admin` y `view` sobre `sisventas-api` (`pol-svc-migracion`); `view-users` y
  `view-organizations` (sin ellos los listados filtrados por FGAP salen vacíos). Cliente habilitado solo si
  `SV_IDP_MIGRACION_HABILITADO=true`.
- Mapa `legacy → v2`: en la BD de Organización (`empresas|establecimientos|usuarios_empresa.legacy_id`) y en
  `salida/organizacion-mapa.json`; en la de Catálogo (`legacy_id` de cada tabla) y en `salida/catalogo-mapa.json`; en la de Clientes
  (`clientes.legacy_id`) y en `salida/clientes-mapa.json`; en la de Precios (`listas_precios.legacy_ref`) y en `salida/precios-mapa.json`; en la de Inventario (`lotes.legacy_id`) y en `salida/inventario-mapa.json`. Los
  módulos siguientes lo leen de ahí.

## Reglas de oro

- No modificar nada fuera de `sisventas-v2/`. El legado (`Angular-Frontend`, `Java-Backend`, `bd`) es solo lectura.
- Nunca leer ni escribir el MySQL local del host (`MySQL80:3306`) en pruebas: solo `mysql-prueba` (la integración exige
  `@tcp(mysql-prueba:` en los DSN). Datos sintéticos de prueba: ids > 9000, emails `@ejemplo.test`.
- Sin secretos en git: `.env`, `salida/`, certificados y llaves están en `.gitignore`; `gitleaks detect` debe salir
  limpio. No copiar secretos del legado. Las columnas de credenciales del legado no se leen. La clave de prueba no se
  imprime.
- E/S no bloqueante, deadlines y cancelación (ADR-007). Multiempresa: tenant del token + RLS (ADR-005).
- Si una decisión no está en la spec o en una ADR aceptada: detenerse y preguntar.
- Rama principal `master`. Una tarea de `tasks.md` = una rama `tarea/<spec>-<Tn>` = un PR. Commits convencionales. Sin
  merge sin revisión del usuario.
- Al terminar una tarea: marcar la casilla en `.specs/<spec>/tasks.md`, actualizar `trazabilidad.md`/`preguntas.md` si
  corresponde y este archivo si cambian comandos o convenciones.
