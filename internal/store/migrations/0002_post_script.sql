-- Post-sync hook: a shell script that runs after the rsync transfer.
ALTER TABLE sync_jobs ADD COLUMN post_script TEXT NOT NULL DEFAULT '';
-- success | always | failure
ALTER TABLE sync_jobs ADD COLUMN post_script_when TEXT NOT NULL DEFAULT 'success';
