-- name: CreateRestoreDrill :one
INSERT INTO restore_drills (
    profile_id,
    execution_id,
    status,
    request_id,
    reset_baseline,
    requested_by_user_id,
    requested_by_key_id
) VALUES (
    $1,$2,$3,$4,$5,$6,$7
)
RETURNING *;

-- name: UpdateRestoreDrill :one
UPDATE restore_drills
SET
    status = $2,
    database_name = $3,
    started_at = $4,
    finished_at = $5,
    duration = $6,
    table_count = $7,
    row_count = $8,
    checks = COALESCE($9, checks),
    table_counts = COALESCE($10, table_counts),
    logs = COALESCE($11, logs),
    error_message = $12
WHERE id = $1
RETURNING *;

-- name: GetRestoreDrill :one
SELECT *
FROM restore_drills
WHERE id = $1
LIMIT 1;

-- name: GetActiveRestoreDrillByProfile :one
SELECT *
FROM restore_drills
WHERE profile_id = $1
  AND status IN ('pending', 'running')
ORDER BY created_at DESC
LIMIT 1;

-- name: GetLatestPassingRestoreDrill :one
SELECT *
FROM restore_drills
WHERE profile_id = $1
  AND status = 'passed'
ORDER BY finished_at DESC
LIMIT 1;

-- name: ListRestoreDrillsPage :many
SELECT *
FROM restore_drills
WHERE (sqlc.arg(cursor_time)::timestamptz IS NULL OR (created_at, id) < (sqlc.arg(cursor_time), sqlc.arg(cursor_id)::uuid))
ORDER BY created_at DESC, id DESC
LIMIT sqlc.arg(page_limit);

-- name: ListRestoreDrillsByProfilePage :many
SELECT *
FROM restore_drills
WHERE profile_id = sqlc.arg(profile_id)
  AND (sqlc.arg(cursor_time)::timestamptz IS NULL OR (created_at, id) < (sqlc.arg(cursor_time), sqlc.arg(cursor_id)::uuid))
ORDER BY created_at DESC, id DESC
LIMIT sqlc.arg(page_limit);

-- name: ReconcileInterruptedRestoreDrills :execrows
UPDATE restore_drills
SET
    status = 'failed',
    finished_at = now(),
    error_message = COALESCE(NULLIF(error_message, ''), 'interrupted by restart')
WHERE status IN ('pending', 'running');
