-- name: CreateSyncLog :one
INSERT INTO sync_log (
    user_id, account_id, sync_type, status, source_file, trades_added, execs_added, message
) VALUES (
    ?, ?, ?, ?, ?, ?, ?, ?
)
RETURNING *;

-- name: ListSyncLogRecent :many
SELECT * FROM sync_log WHERE user_id = ? ORDER BY synced_at DESC LIMIT ?;

-- name: ListLastSyncByType :many
-- Newest row per sync_type for the user (the dashboard's last-sync panel).
-- Grouped MAX(id) instead of a correlated subquery: the old form rescanned
-- the whole per-user history once per row (quadratic in table size).
SELECT s.* FROM sync_log s
JOIN (
    SELECT MAX(l.id) AS id FROM sync_log l WHERE l.user_id = ? GROUP BY l.sync_type
) latest ON latest.id = s.id
ORDER BY s.synced_at DESC;

-- name: ListLastAPISyncPerAccount :many
-- Latest API-sync row per account for one sync_type ('topstepx_api' /
-- 'ibkr_api'), for settings/accounts display. Grouped MAX(id) for the same
-- reason as ListLastSyncByType.
SELECT s.account_id, s.synced_at, s.status, s.message, s.execs_added
FROM sync_log s
JOIN (
    SELECT MAX(l.id) AS id FROM sync_log l
    WHERE l.user_id = ? AND l.sync_type = ? AND l.account_id IS NOT NULL
    GROUP BY l.account_id
) latest ON latest.id = s.id
ORDER BY s.synced_at DESC;

-- name: PurgeSyncLogBatch :execrows
-- Retention for API polling rows (topstepx_api / ibkr_api). Each poll writes
-- one row per account, thousands a day, so without this the table grows
-- without bound and every reader slows down. Deleted: rows older than the
-- no-op cutoff that added nothing and did not error, and rows older than the
-- event cutoff regardless. Always kept: CSV import rows (an audit trail of
-- files), the newest row per user and type (dashboard panel) and the newest
-- per user, type and account (settings page). Batched so the write lock
-- stays short; the caller loops until a batch deletes nothing.
DELETE FROM sync_log WHERE id IN (
    SELECT id FROM sync_log
    WHERE sync_type IN ('topstepx_api', 'ibkr_api')
      AND (
            (synced_at < datetime('now', sqlc.arg(noop_age))
             AND execs_added = 0 AND trades_added = 0 AND status <> 'error')
         OR synced_at < datetime('now', sqlc.arg(event_age))
      )
      AND id NOT IN (SELECT MAX(id) FROM sync_log GROUP BY user_id, sync_type)
      AND id NOT IN (SELECT MAX(id) FROM sync_log WHERE account_id IS NOT NULL GROUP BY user_id, sync_type, account_id)
    LIMIT sqlc.arg(batch)
);

-- name: ListLatestAPISyncs :many
-- The newest API-sync row per user, type and account over all users, for the
-- admin status page. Rows without an account are sign-in failures.
SELECT s.id, s.user_id, u.username, s.sync_type, s.account_id, a.name AS account_name, a.active,
       s.synced_at, s.status, s.message
FROM sync_log s
JOIN (
    SELECT MAX(l.id) AS id FROM sync_log l
    WHERE l.sync_type IN ('topstepx_api', 'ibkr_api')
    GROUP BY l.user_id, l.sync_type, l.account_id
) latest ON latest.id = s.id
JOIN users u ON u.id = s.user_id AND u.is_active = 1
LEFT JOIN accounts a ON a.id = s.account_id
ORDER BY u.username, s.sync_type, a.name;

-- name: ListLatestFileImports :many
-- The newest file import per user, for the admin status page.
SELECT s.user_id, u.username, s.synced_at, s.status, s.source_file, s.message
FROM sync_log s
JOIN (
    SELECT MAX(l.id) AS id FROM sync_log l
    WHERE l.sync_type NOT IN ('topstepx_api', 'ibkr_api')
    GROUP BY l.user_id
) latest ON latest.id = s.id
JOIN users u ON u.id = s.user_id AND u.is_active = 1
ORDER BY u.username;

-- name: LastMotiveWaveImportAt :one
-- When any user last imported a MotiveWave export; what a fill mail failed
-- to deliver before that is taken as covered by the export.
SELECT synced_at FROM sync_log
WHERE sync_type = 'motivewave_csv' AND status = 'success'
ORDER BY id DESC LIMIT 1;
