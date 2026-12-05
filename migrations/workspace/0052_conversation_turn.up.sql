-- Conversation Turn 2.0 (docs/conversational-runtime-refactoring.md §3, §8):
-- every incoming message becomes an INDEPENDENT execution unit. The turn row
-- carries the immutable context boundary (through_seq = the message sequence),
-- a recoverable lease (claim / heartbeat / expiry) and the atomic result
-- commit. Turns never wait for each other: the per-conversation advisory lock
-- of the old direct path is replaced by a per-row claim here.
CREATE TABLE IF NOT EXISTS public.conversation_turn (
    id TEXT PRIMARY KEY,
    conversation_id TEXT NOT NULL REFERENCES public.conversation(id) ON DELETE CASCADE,
    message_id TEXT NOT NULL REFERENCES public.conversation_message(id) ON DELETE CASCADE,

    sequence BIGINT NOT NULL,
    through_seq BIGINT NOT NULL,

    status TEXT NOT NULL DEFAULT 'queued'
        CHECK (status IN ('queued','processing','completed','failed','cancelled','retryable_failure')),

    context_version BIGINT NOT NULL DEFAULT 0,
    context_snapshot JSONB,

    lease_owner TEXT,
    lease_until TIMESTAMPTZ,

    attempt INTEGER NOT NULL DEFAULT 0,
    last_error TEXT,

    started_at TIMESTAMPTZ,
    completed_at TIMESTAMPTZ,

    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),

    UNIQUE(conversation_id, message_id),
    UNIQUE(conversation_id, sequence)
);

CREATE INDEX IF NOT EXISTS conversation_turn_queue_idx
    ON public.conversation_turn(status, created_at)
    WHERE status IN ('queued','retryable_failure');
CREATE INDEX IF NOT EXISTS conversation_turn_lease_idx
    ON public.conversation_turn(lease_until)
    WHERE status = 'processing';
