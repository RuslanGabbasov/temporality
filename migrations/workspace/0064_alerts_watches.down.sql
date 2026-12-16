-- Откат Alert и Watch: удаляются реестр алертов Alert Engine и подписки
-- Watch Service (docs/execution-control-plane.md §3.10, §3.9).

DROP TABLE IF EXISTS public.workspace_watch;
DROP TABLE IF EXISTS public.workspace_alert;
