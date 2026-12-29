-- Откат правки сообщения: статусы edited/superseded исчезают, а сами
-- сообщения остаются. Вытесненные сообщения возвращаются в активную историю,
-- потому что другого места, где они видны, после отката нет.

UPDATE public.conversation_message SET status = 'received' WHERE status IN ('edited','superseded');

DROP INDEX IF EXISTS conversation_message_active_history_idx;

ALTER TABLE public.conversation_message
    DROP CONSTRAINT IF EXISTS conversation_message_status_check;

ALTER TABLE public.conversation_message
    ADD CONSTRAINT conversation_message_status_check
    CHECK (status IN ('received','persisted','queued','processing','completed','retryable_failure','failed','cancelled'));
