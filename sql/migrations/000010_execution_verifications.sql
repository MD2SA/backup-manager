-- +goose Up

-- Latest integrity check per stored copy. One row per execution/provider, so a
-- scheduled re-check overwrites the previous result instead of growing history.
CREATE TABLE execution_verifications (
    execution_id UUID NOT NULL REFERENCES executions(id) ON DELETE CASCADE,
    provider_id  UUID NOT NULL REFERENCES storage_providers(id) ON DELETE CASCADE,
    status TEXT NOT NULL
        CHECK (status IN ('ok', 'failed', 'skipped')),
    checksum_verified BOOLEAN NOT NULL DEFAULT false,
    checked_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    duration_ms BIGINT NOT NULL DEFAULT 0,
    error_message TEXT,
    PRIMARY KEY (execution_id, provider_id)
);

CREATE INDEX execution_verifications_checked_at_idx
    ON execution_verifications (checked_at);

-- +goose Down
DROP TABLE execution_verifications;
