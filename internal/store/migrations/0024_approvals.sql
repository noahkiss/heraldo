-- Approvals: a question a sender asks the owner, with allow and deny
-- choices. The asking event is stored as usual and never changes; this row
-- is the live state. spec holds the question as JSON: title, source,
-- project, allow and deny. created_by is the name of the token that asked,
-- which may not answer. The first answer, or the expiry, is final.
CREATE TABLE approvals (
    id               TEXT PRIMARY KEY,
    event_id         TEXT NOT NULL UNIQUE,
    created_at       TEXT NOT NULL,
    created_by       TEXT NOT NULL DEFAULT '',
    expires_at       TEXT,
    on_timeout       TEXT,
    spec             TEXT NOT NULL,
    state            TEXT NOT NULL DEFAULT 'pending',
    choice           TEXT,
    note             TEXT,
    answered_at      TEXT,
    answered_by      TEXT,
    outcome_event_id TEXT
);
CREATE INDEX approvals_pending ON approvals (expires_at) WHERE state = 'pending';
CREATE INDEX approvals_outcome ON approvals (outcome_event_id) WHERE outcome_event_id IS NOT NULL;
