# Memberships API

Requires `migrations/002_memberships.sql` on the database (the movements list, the report and the
dashboard read `parkplanesmembresia`). Every route is under `/api` and needs the same
`Authorization: Bearer <token>` as the rest of the web API. Errors are `{"error": "message"}`.

Roles: `admin` and `supervisor` read; only `admin` changes data (the others get `403 Forbidden`).
The institution is always the caller's own. Membership dates are local days
(America/El_Salvador) written `yyyy-MM-dd`; a membership is valid through the whole `fin` day.
The membership endpoints use camelCase names, like the Java API the POS talks to; the fields added
to existing endpoints keep their snake_case style.

## Plans

A plan's `codigoPresupuestario` must not be the `codigo_presup` of any rate of the institution nor
of another plan (`409`): the POS treats a plan code as a free exit. The rate admin
(`POST /admin/rates`, `PUT /admin/rates/:codigo`) now answers `409` with
`"this budget code belongs to a membership plan of your institution"` for a code a plan uses.
The code of a plan cannot change after it is created.

### `GET /api/membership-plans` (admin, supervisor)

All plans of the institution, active or not, ordered by description.

```json
[
  {"id": 1, "codigoPresupuestario": 9001, "descripcion": "Membresía mensual",
   "duracion": 1, "unidad": "M", "precio": 25, "vigente": true}
]
```

### `POST /api/membership-plans` (admin) -> `201`, the created plan

```json
{"codigoPresupuestario": 9002, "descripcion": "Membresía 15 días", "duracion": 15,
 "unidad": "D", "precio": 15.5, "vigente": true}
```

Rules: `codigoPresupuestario` positive integer; `descripcion` trimmed, 1-50 characters; `duracion`
1-366; `unidad` `"M"` (months) or `"D"` (days), case-insensitive; `precio` 0-100000 with at most 2
decimals. Errors: `400` invalid or unreadable JSON, `409` code used by a rate or another plan.

### `PUT /api/membership-plans/:id` (admin) -> `200`, the updated plan

Same body as POST; every field is rewritten. `codigoPresupuestario` may be omitted; if sent it must
equal the current code (`400` otherwise). Setting `vigente` to `false` retires the plan for new
sales; existing periods and movements keep it. Errors: `400`, `404` unknown plan.

## Memberships

### `GET /api/memberships?estado=&placa=` (admin, supervisor)

`estado`: `vigente` (more than 7 days left), `por_vencer` (latest end within the next 7 days,
today included), `vencida`, `todas`. Without `estado` it lists `vigente` and `por_vencer`, the
ones about to end first; `vencida` and `todas` list the most recent end first. An unknown value is
`400`. `placa` keeps the memberships whose plate contains the text, normalized like the app
(uppercase, letters and digits only).

```json
[
  {"id": 7, "placa": "P123ABC", "fin": "2026-12-19", "estado": "vigente",
   "diasRestantes": 14, "planDescripcion": "Membresía mensual"}
]
```

`fin` is the latest end of all its periods. `diasRestantes` counts the days after today the
membership still covers (0 when it ends today or already expired). `planDescripcion` is the plan
of the latest paid period (a courtesy period keeps it), empty if none.

### `GET /api/memberships/:id` (admin, supervisor)

`404` for an id of another institution.

```json
{
  "id": 7, "placa": "P123ABC", "fin": "2026-12-24", "estado": "vigente",
  "diasRestantes": 19, "planDescripcion": "Membresía mensual",
  "periodos": [
    {"id": "0b9d7a6e-5f6c-4a5e-8f3a-2f1c1b7c9e11", "tipo": "compra", "planId": 1,
     "planDescripcion": "Membresía mensual", "inicio": "2026-11-20", "fin": "2026-12-19",
     "monto": 25, "motivo": "", "usuario": "operador@example.com",
     "fechaHoraVenta": "2026-11-20T08:15:00", "ubicacionId": 8, "ubicacion": "Parqueo central"},
    {"id": "5c1e0d58-1d62-4b0d-9d1e-0d6a9a6b7f22", "tipo": "cortesia", "planId": null,
     "planDescripcion": "", "inicio": "2026-12-20", "fin": "2026-12-24", "monto": 0,
     "motivo": "Cliente frecuente", "usuario": "admin@example.com",
     "fechaHoraVenta": "2026-12-05T10:00:00", "ubicacionId": null, "ubicacion": ""}
  ],
  "cambiosPlaca": [
    {"periodoId": "0b9d7a6e-5f6c-4a5e-8f3a-2f1c1b7c9e11", "placaAnterior": "OLD1234",
     "placaNueva": "P123ABC", "observaciones": "Cambio de placa solicitado por el cliente: OLD1234 → P123ABC",
     "usuario": "admin@example.com", "fechaHora": "2026-11-28T15:30:00"}
  ],
  "cambioPlaca": {
    "disponible": true,
    "motivo": "",
    "plantillaObservaciones": "Cambio de placa solicitado por el cliente: P123ABC → {nueva}"
  }
}
```

`periodos` are oldest first; `tipo` is `compra`, `extension` (paid) or `cortesia`.
`cambioPlaca.disponible` tells whether the plate can change now; when `false`, `motivo` says why.
`plantillaObservaciones` is the observations prefill: the UI shows it in an editable field,
replacing `{nueva}` with the new plate as it is typed (`observaciones` is required on the change).

### `POST /api/memberships/:id/courtesy` (admin) -> `201`, the new period

```json
{"dias": 10, "motivo": "Cliente frecuente"}
```

`dias` 1-31; `motivo` required, trimmed, at most 200 characters. The period (`tipo` `cortesia`, no
plan, `monto` 0, `usuario` the caller) starts the day after the latest end when the membership is
still valid, otherwise today, and lasts `dias` days. It does not count for the limit of one paid
period ahead. Response: a period like the ones in `periodos`. Errors: `400`, `404`, `409`
(`"this membership is busy, try again"` when another request holds the membership row for more than
5 seconds, or after 3 attempts lost to deadlocks; only deadlocks are retried).

### `POST /api/memberships/:id/plate-change` (admin) -> `201`, the history record

```json
{"placaNueva": "xyz-987", "observaciones": "Cambio de placa solicitado por el cliente: P123ABC → XYZ987"}
```

`placaNueva` is normalized (uppercase letters and digits, 3-10); `observaciones` required, trimmed,
at most 200 characters. Response:

```json
{"periodoId": "0b9d7a6e-5f6c-4a5e-8f3a-2f1c1b7c9e11", "placaAnterior": "P123ABC",
 "placaNueva": "XYZ987", "observaciones": "...", "usuario": "admin@example.com",
 "fechaHora": "2026-12-05T10:00:00"}
```

Errors: `400` same plate, unusable plate or missing observations; `404`; `409` when no paid period
covers today (`"the plate can only change while a paid period of the membership is current"`),
when the plate already changed during that period (`"the plate was already changed during the
current paid period"`), or when the new plate already has a membership
(`"this plate already has a membership"`).

## Existing endpoints

- `GET /api/movements`: each movement has `membresia` (`"visita"` for a plan-coded movement with
  `monto_total` 0, `"venta"` for one with `monto_total` > 0, `""` otherwise; annulled movements are
  `""`) and `tarifa_descripcion` falls back to the plan description when no rate matches. New
  optional filter `membresia=visitas` (plate, entry, exit, time inside, plan of every membership
  visit) or `membresia=ventas`; other values are `400`. `total_ingresos` still adds everything;
  new `total_ingresos_membresias` (membership sales) and `total_ingresos_parqueo` split it. A
  membership movement that is still inside projects `$0` (`estado=activos`, `proyeccion=true`).
- `GET /api/reports/movements`: same `membresia` filter and `membresia` field per movement;
  `resumen` keeps its fields and adds `ingresos_parqueo`, `ingresos_membresias`,
  `ventas_membresia` and `visitas_membresia`. `resumen.ingresos` still adds everything.
- `GET /api/dashboard/stats`: keeps `total`, `activos`, `ingresos` (everything) and adds
  `ingresos_parqueo`, `ingresos_membresias` and `visitas_membresia` (today's membership visits).
- `PATCH /api/movements/:pagoId/tarifa`: `400` `"membership tickets cannot change rate"` for a
  ticket with a plan code, and `400` `"a membership plan cannot be used as a ticket rate"` when the
  new code is a plan code.

## Integration test

The SQL of the memberships (list, detail, courtesy chaining, plate change, budget code conflicts
and their locks, income split) is covered by a test that needs a real MySQL, so it only runs with
the `integration` build tag and a DSN; `go test ./...` never needs a database.

1. Create an empty database whose name ends with `_test` and load `parqueos.sql` (without its
   `CREATE DATABASE`/`USE` lines; add `CREATE TABLE instituciones (id SMALLINT PRIMARY KEY, nombre
   VARCHAR(50));` first if the dump lacks it) and then `migrations/002_memberships.sql`.
2. `PARQUEO_TEST_MYSQL_DSN='user:pass@tcp(127.0.0.1:3306)/parqueo_test?parseTime=True&loc=Local&charset=utf8mb4' go test -tags integration ./internal/repository/`

The test deletes every row of the parqueo tables and refuses a database whose name does not end
with `_test`. It takes about 15 seconds (it waits out one 5-second lock wait).
