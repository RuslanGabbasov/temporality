-- Rollback drops the turn ledger. Conversation messages, responses and the
-- task links are untouched — the turn row is derivable state, not history.
DROP TABLE IF EXISTS public.conversation_turn;
