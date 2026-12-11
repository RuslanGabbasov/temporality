-- Скрытые (архивированные) потоки диалогов Desktop (§3.2 редизайна UX):
-- удаление диалога. Раны и делегирования агентам — неизменяемая история,
-- удалить их нельзя, поэтому пользователь скрывает поток из списка
-- (collectAgentTasks не показывает скрытые потоки). Привязка принадлежит
-- пользователю: чужие скрытия не влияют на чужие списки. Идемпотентно
-- на повторный прогон (MigrateAll).
CREATE TABLE IF NOT EXISTS public.desktop_hidden_dialogs (
    user_id TEXT NOT NULL,
    thread_id TEXT NOT NULL,
    hidden_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (user_id, thread_id)
);
