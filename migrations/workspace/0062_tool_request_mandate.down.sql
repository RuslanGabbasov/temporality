-- Откат: снять привязку мандата от tool-запросов.

DROP INDEX IF EXISTS public.desktop_tool_request_mandate_idx;
ALTER TABLE public.desktop_tool_request DROP COLUMN IF EXISTS mandate_id;
