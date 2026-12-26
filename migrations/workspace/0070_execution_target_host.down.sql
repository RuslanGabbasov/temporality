-- Откат домашних путей workstation-цели (§3.2).

ALTER TABLE public.execution_target DROP COLUMN IF EXISTS host_home;
ALTER TABLE public.execution_target DROP COLUMN IF EXISTS host_user;
