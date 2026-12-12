-- Allow CHECK_FAILED as a persisted check result status.
--
-- SQLite cannot modify a CHECK constraint in place, so the table is rebuilt.
-- Every existing row, index, and foreign-key relationship is preserved.
-- This migration runs inside the transaction owned by Store.Migrate.

CREATE TABLE check_results_new (
    id                INTEGER PRIMARY KEY AUTOINCREMENT,
    monitor_id        TEXT NOT NULL REFERENCES monitors(id) ON DELETE RESTRICT,
    checked_at        INTEGER NOT NULL,
    completed_at      INTEGER NOT NULL,
    status            TEXT NOT NULL CHECK (status IN ('UP', 'HTTP_ERROR', 'UNREACHABLE', 'CHECK_FAILED')),
    http_status_code  INTEGER,
    latency_ms        REAL NOT NULL CHECK (latency_ms >= 0),
    total_duration_ms REAL NOT NULL CHECK (total_duration_ms >= 0),
    attempts          INTEGER NOT NULL CHECK (attempts >= 1),
    error_message     TEXT,
    CHECK (completed_at >= checked_at)
);

INSERT INTO check_results_new
    (id, monitor_id, checked_at, completed_at, status, http_status_code,
     latency_ms, total_duration_ms, attempts, error_message)
SELECT id, monitor_id, checked_at, completed_at, status, http_status_code,
       latency_ms, total_duration_ms, attempts, error_message
FROM check_results;

-- Copying explicit IDs updates sqlite_sequence to the largest surviving ID.
-- After retention pruning that can be lower than the original high-water mark,
-- which would allow previously consumed IDs to be reused. Restore the old
-- sequence into the rebuilt table before the old table (and its sequence row)
-- is dropped. Both statements are no-ops when there is nothing to preserve.
UPDATE sqlite_sequence
SET seq = (SELECT seq FROM sqlite_sequence WHERE name = 'check_results')
WHERE name = 'check_results_new'
  AND EXISTS (
      SELECT 1 FROM sqlite_sequence AS old
      WHERE old.name = 'check_results'
        AND old.seq > COALESCE(
            (SELECT seq FROM sqlite_sequence AS current
             WHERE current.name = 'check_results_new'), 0)
  );

INSERT INTO sqlite_sequence (name, seq)
SELECT 'check_results_new', seq
FROM sqlite_sequence
WHERE name = 'check_results'
  AND NOT EXISTS (
      SELECT 1 FROM sqlite_sequence WHERE name = 'check_results_new'
  );

DROP TABLE check_results;

ALTER TABLE check_results_new RENAME TO check_results;

CREATE INDEX idx_check_results_monitor_checked
    ON check_results (monitor_id, checked_at DESC);

-- Supports retention pruning without scanning the whole table.
CREATE INDEX idx_check_results_checked
    ON check_results (checked_at);
