-- Run-владелец запроса локального исполнения: события инструмента
-- привязываются к трейсу рана (context.run в журнале наблюдений).
ALTER TABLE desktop_tool_request ADD COLUMN IF NOT EXISTS run_id text NOT NULL DEFAULT '';
