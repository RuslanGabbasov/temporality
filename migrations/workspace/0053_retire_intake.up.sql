-- Retire the legacy intake engine's system rows (docs/conversational-
-- runtime-refactoring.md §17): the classification pipeline is gone from the
-- code — bootstrapIntake no longer creates these and no run can start in
-- them. Fresh installs never see them.
--
-- Old installs: the rows hard-delete only when nothing anchors to them —
-- workspace_run cascades FROM the project and loses attribution (SET NULL)
-- FROM the agent, so a blind delete would destroy or de-attribute history.
-- Otherwise the project archives (hidden from every project list and from
-- background launch resolution, §5.5) and the agent disables. The surviving
-- rows keep legacy runs addressable and old HITL asks answerable while they
-- drain; IntakeProjectID in code is the matching historical anchor.
DELETE FROM workspace_agent
 WHERE id = 'intake'
   AND NOT EXISTS (SELECT 1 FROM workspace_run WHERE agent_id = 'intake')
   AND NOT EXISTS (SELECT 1 FROM workspace_task WHERE agent_id = 'intake');

DELETE FROM workspace_project
 WHERE id = 'intake'
   AND NOT EXISTS (SELECT 1 FROM workspace_run WHERE project_id = 'intake');

UPDATE workspace_agent SET enabled = false, updated_at = now() WHERE id = 'intake';
UPDATE workspace_project SET archived = true, updated_at = now() WHERE id = 'intake';
