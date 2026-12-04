-- +goose Up

-- Optional per-profile restore drill schedule. Empty/NULL disables drills.
ALTER TABLE profiles ADD COLUMN drill_schedule TEXT;

-- Scheduled restore drills. Each row records one attempt to restore the latest
-- successful backup of a profile into an ephemeral database and verify it.
CREATE TABLE restore_drills (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    profile_id UUID NOT NULL REFERENCES profiles(id) ON DELETE CASCADE,
    -- Drill history survives retention deleting the artifact: the row counts
    -- remain useful as the next drill's baseline.
    execution_id UUID REFERENCES executions(id) ON DELETE SET NULL,
    status TEXT NOT NULL
        CHECK (status IN ('pending', 'running', 'passed', 'failed')),
    request_id TEXT NOT NULL DEFAULT '',
    reset_baseline BOOLEAN NOT NULL DEFAULT false,
    database_name TEXT NOT NULL DEFAULT '',
    started_at TIMESTAMPTZ,
    finished_at TIMESTAMPTZ,
    duration INTERVAL,
    table_count INT NOT NULL DEFAULT 0,
    row_count BIGINT NOT NULL DEFAULT 0,
    checks JSONB NOT NULL DEFAULT '[]',
    table_counts JSONB NOT NULL DEFAULT '{}',
    logs JSONB NOT NULL DEFAULT '[]',
    error_message TEXT,
    requested_by_user_id UUID REFERENCES users(id) ON DELETE SET NULL,
    requested_by_key_id UUID REFERENCES api_keys(id) ON DELETE SET NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE INDEX restore_drills_created_id_idx
    ON restore_drills (created_at DESC, id DESC);

CREATE INDEX restore_drills_profile_created_idx
    ON restore_drills (profile_id, created_at DESC);

CREATE INDEX restore_drills_execution_idx
    ON restore_drills (execution_id, created_at DESC);

-- At most one active drill per profile, even with concurrent requests.
CREATE UNIQUE INDEX restore_drills_one_active_per_profile
    ON restore_drills (profile_id)
    WHERE status IN ('pending', 'running');

-- +goose Down
DROP TABLE restore_drills;
ALTER TABLE profiles DROP COLUMN drill_schedule;
