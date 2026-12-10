-- Initial monitoring schema.
--
-- All timestamps are INTEGER Unix milliseconds, sorted numerically. RFC3339Nano
-- text is deliberately not used because trailing-zero trimming breaks
-- lexicographic ordering.

CREATE TABLE monitors (
    id                    TEXT PRIMARY KEY,
    name                  TEXT NOT NULL DEFAULT '',
    url                   TEXT NOT NULL,
    interval_ms           INTEGER NOT NULL CHECK (interval_ms > 0),
    timeout_ms            INTEGER NOT NULL CHECK (timeout_ms > 0),
    retries               INTEGER NOT NULL DEFAULT 1 CHECK (retries >= 0),
    enabled               INTEGER NOT NULL DEFAULT 1 CHECK (enabled IN (0, 1)),
    current_status        TEXT NOT NULL DEFAULT 'UNKNOWN'
                              CHECK (current_status IN ('UNKNOWN', 'UP', 'DOWN')),
    consecutive_failures  INTEGER NOT NULL DEFAULT 0 CHECK (consecutive_failures >= 0),
    consecutive_successes INTEGER NOT NULL DEFAULT 0 CHECK (consecutive_successes >= 0),
    last_checked_at       INTEGER,
    last_success_at       INTEGER,
    last_failure_at       INTEGER,
    created_at            INTEGER NOT NULL,
    updated_at            INTEGER NOT NULL
);

CREATE TABLE check_results (
    id                INTEGER PRIMARY KEY AUTOINCREMENT,
    monitor_id        TEXT NOT NULL REFERENCES monitors(id) ON DELETE RESTRICT,
    checked_at        INTEGER NOT NULL,
    completed_at      INTEGER NOT NULL,
    status            TEXT NOT NULL CHECK (status IN ('UP', 'HTTP_ERROR', 'UNREACHABLE')),
    http_status_code  INTEGER,
    latency_ms        REAL NOT NULL CHECK (latency_ms >= 0),
    total_duration_ms REAL NOT NULL CHECK (total_duration_ms >= 0),
    attempts          INTEGER NOT NULL CHECK (attempts >= 1),
    error_message     TEXT,
    CHECK (completed_at >= checked_at)
);

CREATE INDEX idx_check_results_monitor_checked
    ON check_results (monitor_id, checked_at DESC);

-- Supports retention pruning without scanning the whole table.
CREATE INDEX idx_check_results_checked
    ON check_results (checked_at);

CREATE TABLE incidents (
    id           INTEGER PRIMARY KEY AUTOINCREMENT,
    monitor_id   TEXT NOT NULL REFERENCES monitors(id) ON DELETE RESTRICT,
    started_at   INTEGER NOT NULL,
    resolved_at  INTEGER,
    cause        TEXT,
    resolution   TEXT,
    created_at   INTEGER NOT NULL
);

-- A monitor can have at most one open incident.
CREATE UNIQUE INDEX incidents_one_open_per_monitor
    ON incidents (monitor_id) WHERE resolved_at IS NULL;

CREATE INDEX idx_incidents_monitor_started
    ON incidents (monitor_id, started_at DESC);
