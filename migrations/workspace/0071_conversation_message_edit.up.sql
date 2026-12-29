-- Правка сообщения человеком и перезапуск разговора с этого шага.
--
-- «Я не могу исправить сообщение в чате, чтобы перезапустить цикл разговора
-- с этого шага, как это сделано сейчас во всех харнесах.»
--
-- Правка сообщения переписывает его текст, а всё, что было ПОСЛЕ него,
-- уходит из активной ветки разговора: и из ленты, и из контекста модели.
-- История при этом НЕ удаляется — Temporality никогда не стирает
-- произошедшее, — она помечается вытесненной и остаётся в базе для разбора.
--
-- Новые статусы:
--   edited     — человек исправил это сообщение; с него разговор пошёл заново;
--   superseded — сообщение вытеснено правкой более раннего сообщения и в
--                активную историю не входит.
--
-- Ограничение статуса расширяется, а не заменяется: прежние значения остаются
-- в силе. Idempotent on re-run (MigrateAll).

ALTER TABLE public.conversation_message
    DROP CONSTRAINT IF EXISTS conversation_message_status_check;

ALTER TABLE public.conversation_message
    ADD CONSTRAINT conversation_message_status_check
    CHECK (status IN ('received','persisted','queued','processing','completed',
                      'retryable_failure','failed','cancelled','edited','superseded'));

-- Активная история разговора читается на каждом ходе и при открытии чата.
CREATE INDEX IF NOT EXISTS conversation_message_active_history_idx
    ON public.conversation_message (conversation_id, sequence)
    WHERE status <> 'superseded';
