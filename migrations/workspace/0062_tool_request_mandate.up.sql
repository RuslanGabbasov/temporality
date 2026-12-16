-- Unified Execution Environment (§8, §12.3): каждая операция несёт Mandate ID —
-- проверка полномочий проходит через единый Dispatcher, а событие операции
-- связано с Run, Mandate и Target. Idempotent on re-run (MigrateAll).

ALTER TABLE public.desktop_tool_request ADD COLUMN IF NOT EXISTS mandate_id TEXT NOT NULL DEFAULT '';
CREATE INDEX IF NOT EXISTS desktop_tool_request_mandate_idx ON public.desktop_tool_request (mandate_id);
