-- Unified responsibility scheme (docs/personal-work-os.md §4.3): the task
-- row's owner_id is the single source of truth for «Ответственный» —
-- participant rows never carry an owner role (it duplicated the field and
-- could disagree with it). Legacy rows are dropped; any payload still sending
-- role=owner folds to contributor (workspace.NormalizeParticipantRole).
DELETE FROM public.work_task_participant WHERE role = 'owner';
