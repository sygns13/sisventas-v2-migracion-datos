# CLAUDE.md — sisventas-v2/migracion-datos

Guía para Claude Code en este repo. Spec: [`../../.specs/plan-migracion.md`](../../.specs/plan-migracion.md), ADR-017
(herramienta de migración) y la sección "Modelo de datos y migración" del `design.md` de cada componente
(`../../.specs/<NN-componente>/`). Estructura de repos: ADR-018 (`../../.specs/adr/`).

## Qué es

CLI ETL en Go (ADR-017): lee el MySQL legado **solo con `SELECT`** y carga cada servicio v2 (un módulo por dueño).
Solo local (R18).

## Comandos

(Se completan con el primer módulo.)

## Arquitectura

(Se completa con el primer módulo.)

## Reglas de oro

- No modificar nada fuera de `sisventas-v2/`. El legado (`Angular-Frontend`, `Java-Backend`, `bd`) es solo lectura.
- Nunca leer ni escribir el MySQL local del host (`MySQL80:3306`) en pruebas: solo el MySQL de prueba cargado desde el
  snapshot de `legado-ref`.
- Sin secretos en git: `.env`, certificados y llaves están en `.gitignore`; `gitleaks detect` debe salir limpio. No copiar
  secretos del legado. Las columnas de credenciales del legado no se leen.
- E/S no bloqueante, deadlines y cancelación (ADR-007). Multiempresa: tenant del token + RLS (ADR-005).
- Si una decisión no está en la spec o en una ADR aceptada: detenerse y preguntar.
- Rama principal `master`. Una tarea de `tasks.md` = una rama `tarea/<spec>-<Tn>` = un PR. Commits convencionales. Sin
  merge sin revisión del usuario.
- Al terminar una tarea: marcar la casilla en `.specs/<spec>/tasks.md`, actualizar `trazabilidad.md`/`preguntas.md` si
  corresponde y este archivo si cambian comandos o convenciones.
