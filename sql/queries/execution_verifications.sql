-- name: UpsertExecutionVerification :one
INSERT INTO execution_verifications (
    execution_id,
    provider_id,
    status,
    checksum_verified,
    checked_at,
    duration_ms,
    error_message
) VALUES (
    $1, $2, $3, $4, now(), $5, $6
)
ON CONFLICT (execution_id, provider_id) DO UPDATE
SET
    status = EXCLUDED.status,
    checksum_verified = EXCLUDED.checksum_verified,
    checked_at = EXCLUDED.checked_at,
    duration_ms = EXCLUDED.duration_ms,
    error_message = EXCLUDED.error_message
RETURNING *;

-- name: GetExecutionVerification :one
SELECT *
FROM execution_verifications
WHERE execution_id = $1
  AND provider_id = $2;

-- name: ListExecutionVerifications :many
SELECT *
FROM execution_verifications
WHERE execution_id = $1
ORDER BY checked_at DESC, provider_id ASC;

-- name: ListVerificationCandidates :many
SELECT e.*
FROM profiles p
CROSS JOIN LATERAL (
    SELECT e.*
    FROM executions e
    WHERE e.profile_id = p.id
      AND e.status = 'success'
      AND (
          -- At least one stored copy is due for a check: either it was never
          -- checked, failed, or passed longer than recheck_after ago.
          EXISTS (
              SELECT 1
              FROM execution_storage es
              WHERE es.execution_id = e.id
                AND NOT EXISTS (
                    SELECT 1
                    FROM execution_verifications v
                    WHERE v.execution_id = es.execution_id
                      AND v.provider_id = es.provider_id
                      AND v.status IN ('ok', 'skipped')
                      AND v.checked_at > now() - sqlc.arg(recheck_after)::interval
                )
          )
          -- Legacy executions recorded only a single storage path.
          OR (
              e.storage_path IS NOT NULL
              AND NOT EXISTS (
                  SELECT 1 FROM execution_storage es WHERE es.execution_id = e.id
              )
          )
      )
    ORDER BY e.created_at DESC, e.id DESC
    LIMIT sqlc.arg(sample_size)
) e
WHERE p.enabled
ORDER BY e.created_at DESC, e.id DESC;
