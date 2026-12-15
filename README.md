# sisventas-v2 / migracion-datos

CLI en Go de la migración de datos del legado (MySQL `sisventas2019`) a la v2 (ADR-017, aceptada). Un módulo por servicio
dueño (`trazabilidad.md` §2). La carga es **solo local** (R18): en producción no se migra nada.

Spec: [`../../.specs/plan-migracion.md`](../../.specs/plan-migracion.md) y la sección "Modelo de datos y migración" del
`design.md` de cada componente. Guía para Claude Code: [`CLAUDE.md`](CLAUDE.md).
