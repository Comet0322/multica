-- A cloud-agent run (Qoder, Open Managed Agents) moves its issue to review at
-- completion only if nobody else wrote the issue since the run took it
-- (qoder_issue_lifecycle.go). The run's marker in agent_task_queue.context is
-- the issue revision it owns. The run's own writes (its comments, its status
-- and field changes through its task token) bump the revision too, so they
-- carry the marker along: an issue write attributed to the run (the
-- multica.source_task_id setting, set by the server for task-token requests)
-- advances the marker only if it still equals the revision the write
-- replaced. Any other write leaves the marker behind for good, so one write
-- by someone else blocks the transition even if the run writes afterwards.
--
-- The run's own task row is written while the issue row is locked. Completion
-- takes the same order (issue, then task).
CREATE OR REPLACE FUNCTION advance_run_issue_revision() RETURNS trigger
LANGUAGE plpgsql AS $$
DECLARE
 run uuid := NULLIF(current_setting('multica.source_task_id', true), '')::uuid;
BEGIN
 IF run IS NOT NULL THEN
  UPDATE agent_task_queue
   SET context = jsonb_set(context, '{qoder_issue_revision}', to_jsonb(NEW.revision))
   WHERE id = run AND issue_id = NEW.id AND status = 'running'
     AND context -> 'qoder_issue_revision' = to_jsonb(OLD.revision);
 END IF;
 RETURN NULL;
END $$;

CREATE TRIGGER advance_run_issue_revision
 AFTER UPDATE OF revision ON issue
 FOR EACH ROW WHEN (NEW.revision > OLD.revision)
 EXECUTE FUNCTION advance_run_issue_revision();
