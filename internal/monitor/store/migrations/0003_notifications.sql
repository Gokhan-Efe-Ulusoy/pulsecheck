-- Notification outbox.
--
-- One notification_events row is written per incident lifecycle transition and
-- one notification_deliveries row per enabled channel. Both are inserted in the
-- same transaction as the check result, monitor state, and incident change, so
-- an incident transition can never commit without its notification intent.
--
-- Timestamps are INTEGER Unix milliseconds, matching the rest of the schema.

CREATE TABLE notification_events (
    id              INTEGER PRIMARY KEY AUTOINCREMENT,
    event_type      TEXT NOT NULL
                        CHECK (event_type IN ('incident.opened', 'incident.resolved')),
    monitor_id      TEXT NOT NULL REFERENCES monitors(id) ON DELETE RESTRICT,
    incident_id     INTEGER NOT NULL REFERENCES incidents(id) ON DELETE RESTRICT,
    occurred_at     INTEGER NOT NULL,
    payload_version INTEGER NOT NULL DEFAULT 1 CHECK (payload_version >= 1),
    payload_json    TEXT NOT NULL,
    created_at      INTEGER NOT NULL
);

-- An incident transition produces exactly one event of each type. This guards
-- against duplicate enqueueing even if a caller re-applies an outcome.
CREATE UNIQUE INDEX notification_events_incident_type
    ON notification_events (incident_id, event_type);

CREATE INDEX notification_events_created_at
    ON notification_events (created_at);

CREATE TABLE notification_deliveries (
    event_id         INTEGER NOT NULL
                        REFERENCES notification_events(id) ON DELETE CASCADE,
    channel_id       TEXT NOT NULL,
    status           TEXT NOT NULL DEFAULT 'PENDING'
                        CHECK (status IN ('PENDING', 'DELIVERED', 'FAILED')),
    attempts         INTEGER NOT NULL DEFAULT 0 CHECK (attempts >= 0),
    next_attempt_at  INTEGER NOT NULL,
    lease_owner      TEXT,
    lease_expires_at INTEGER,
    last_error       TEXT,
    delivered_at     INTEGER,
    updated_at       INTEGER NOT NULL,
    PRIMARY KEY (event_id, channel_id)
);

-- Supports claim, retry, and lease-expiry scans without a full table scan.
CREATE INDEX notification_deliveries_due
    ON notification_deliveries (status, next_attempt_at, lease_expires_at);
