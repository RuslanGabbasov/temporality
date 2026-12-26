-- Домашние пути workstation-цели (docs/unified-execution-enviroment.md §3.2,
-- §4.2): сырые имя пользователя и домашний каталог машины от Desktop
-- Connector ($USER/$HOME). Карточка среды отдаёт их агенту
-- (execution.targets.inspect), а ядро раскрывает ведущую ~ в путях операций
-- workstation до авторизации — модель не выдумывает $HOME (инцидент
-- 2026-12-26: ~/Projects/hh раскрылся в несуществующего пользователя).
--
-- Пустые значения — «машина ещё не сообщала»: перерегистрация узла заполняет,
-- решения пользователя (enabled/revoke) эти колонки не трогают.
--
-- Idempotent on re-run (MigrateAll).

ALTER TABLE public.execution_target ADD COLUMN IF NOT EXISTS host_user TEXT NOT NULL DEFAULT '';
ALTER TABLE public.execution_target ADD COLUMN IF NOT EXISTS host_home TEXT NOT NULL DEFAULT '';
