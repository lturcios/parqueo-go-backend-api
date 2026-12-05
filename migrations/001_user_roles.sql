-- 001_user_roles.sql
-- Adds web roles and an active flag to parkusuarios.
--
-- Run it on the production database BEFORE deploying the backend that reads these
-- columns: the new login and every protected request select `rol` and `activo`.
-- The previous backend, the Android API and the legacy PHP keep working, because both
-- columns have defaults and nothing else changes.
--
-- Roles:
--   admin      whole web panel plus user (and later rate) management
--   supervisor web panel: dashboard, movements, rate change, annulments, reports
--   operador   Android app only, no web access (default for every existing user)
--
-- `activo` = 0 disables a user in the web panel. The Android API does not read it yet.

ALTER TABLE parkusuarios
  ADD COLUMN rol VARCHAR(10) CHARACTER SET utf8mb4 COLLATE utf8mb4_unicode_ci NOT NULL DEFAULT 'operador' AFTER password,
  ADD COLUMN activo TINYINT(1) NOT NULL DEFAULT 1 AFTER rol,
  ADD CONSTRAINT chk_parkusuarios_rol CHECK (rol IN ('admin', 'supervisor', 'operador'));

-- Choose who keeps web access. Replace the example emails before running these lines.
-- `last_time = last_time` keeps the user's last app activity: the column has
-- ON UPDATE CURRENT_TIMESTAMP and would otherwise change to now.
-- Every institution needs at least one admin to manage its users from the web.

-- UPDATE parkusuarios SET rol = 'admin', last_time = last_time
--  WHERE email IN ('admin@example.com');

-- UPDATE parkusuarios SET rol = 'supervisor', last_time = last_time
--  WHERE email IN ('supervisor1@example.com', 'supervisor2@example.com');

-- Check the result:
-- SELECT email, nombre, rol, activo, institucion_id_fk, ubicacion_id_fk FROM parkusuarios ORDER BY rol, email;

-- Rollback (only if the new backend is not deployed):
-- ALTER TABLE parkusuarios DROP CHECK chk_parkusuarios_rol, DROP COLUMN activo, DROP COLUMN rol;
