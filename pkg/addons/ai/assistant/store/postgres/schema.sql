-- The assistant store's schema. It is applied as a whole on every start,
-- under an advisory lock, so every statement is idempotent. There is no
-- version ladder: a change to this file is a new statement that is safe to
-- re-run, or a reset of a development database.
--
-- Every key starts with cluster, the kcp logical cluster that is the tenant.

CREATE TABLE IF NOT EXISTS assistant_sessions (
    cluster       text        NOT NULL,
    id            text        NOT NULL,
    owner_kind    text        NOT NULL,
    owner_name    text        NOT NULL,
    owner_uid     text        NOT NULL,
    created_by    text        NOT NULL,
    visibility    text        NOT NULL,
    title         text        NOT NULL DEFAULT '',
    runtime       text        NOT NULL DEFAULT '',
    model         text        NOT NULL DEFAULT '',
    settings      jsonb,
    runtime_state jsonb,
    archived      boolean     NOT NULL DEFAULT false,
    event_seq     bigint      NOT NULL DEFAULT 0,
    item_seq      bigint      NOT NULL DEFAULT 0,
    created_at    timestamptz NOT NULL,
    updated_at    timestamptz NOT NULL,
    PRIMARY KEY (cluster, id)
);

CREATE INDEX IF NOT EXISTS assistant_sessions_owner
    ON assistant_sessions (cluster, owner_kind, owner_name, owner_uid, archived, updated_at DESC, id DESC);

CREATE INDEX IF NOT EXISTS assistant_sessions_owner_visible
    ON assistant_sessions (cluster, owner_kind, owner_name, owner_uid, archived, updated_at DESC, id DESC)
    WHERE COALESCE(settings->'hidden', 'false'::jsonb) <> 'true'::jsonb;

CREATE INDEX IF NOT EXISTS assistant_sessions_settings
    ON assistant_sessions USING gin (settings)
    WHERE settings IS NOT NULL;

CREATE TABLE IF NOT EXISTS assistant_turns (
    cluster            text        NOT NULL,
    id                 text        NOT NULL,
    session_id         text        NOT NULL,
    actor              text        NOT NULL,
    actor_groups       jsonb,
    trigger            text        NOT NULL DEFAULT '',
    -- NULL, not '', when the caller sent none, so the unique key below
    -- ignores it.
    client_request_id  text,
    mode               text        NOT NULL DEFAULT '',
    status             text        NOT NULL,
    parent_turn_id     text        NOT NULL DEFAULT '',
    checkpoint         jsonb,
    revision           bigint      NOT NULL,
    lease_owner        text        NOT NULL DEFAULT '',
    lease_until        timestamptz,
    cancel_requested   boolean     NOT NULL DEFAULT false,
    input_tokens       bigint      NOT NULL DEFAULT 0,
    output_tokens      bigint      NOT NULL DEFAULT 0,
    cache_read_tokens  bigint      NOT NULL DEFAULT 0,
    cache_write_tokens bigint      NOT NULL DEFAULT 0,
    usd_micros         bigint      NOT NULL DEFAULT 0,
    usage_completeness text        NOT NULL DEFAULT '',
    cost_basis         text        NOT NULL DEFAULT '',
    result             jsonb,
    error              jsonb,
    created_at         timestamptz NOT NULL,
    started_at         timestamptz,
    finished_at        timestamptz,
    worked_ms          bigint      NOT NULL DEFAULT 0,
    running_since      timestamptz,
    PRIMARY KEY (cluster, id),
    FOREIGN KEY (cluster, session_id) REFERENCES assistant_sessions (cluster, id) ON DELETE CASCADE
);

ALTER TABLE assistant_turns ADD COLUMN IF NOT EXISTS running_since timestamptz;
ALTER TABLE assistant_turns ADD COLUMN IF NOT EXISTS cache_read_tokens bigint NOT NULL DEFAULT 0;
ALTER TABLE assistant_turns ADD COLUMN IF NOT EXISTS cache_write_tokens bigint NOT NULL DEFAULT 0;
ALTER TABLE assistant_turns ADD COLUMN IF NOT EXISTS actor_groups jsonb;

CREATE UNIQUE INDEX IF NOT EXISTS assistant_turns_client_request
    ON assistant_turns (cluster, session_id, client_request_id);

CREATE UNIQUE INDEX IF NOT EXISTS assistant_turns_one_active
    ON assistant_turns (cluster, session_id)
    WHERE status IN ('queued', 'running', 'waiting');

CREATE INDEX IF NOT EXISTS assistant_turns_claimable
    ON assistant_turns (created_at)
    WHERE status IN ('queued', 'running', 'waiting');

CREATE TABLE IF NOT EXISTS assistant_items (
    cluster     text        NOT NULL,
    session_id  text        NOT NULL,
    seq         bigint      NOT NULL,
    id          text        NOT NULL,
    turn_id     text        NOT NULL DEFAULT '',
    type        text        NOT NULL,
    role        text        NOT NULL DEFAULT '',
    status      text        NOT NULL,
    phase       text        NOT NULL DEFAULT '',
    content     text        NOT NULL DEFAULT '',
    data        jsonb,
    through_seq bigint      NOT NULL DEFAULT 0,
    created_at  timestamptz NOT NULL,
    updated_at  timestamptz NOT NULL,
    PRIMARY KEY (cluster, session_id, seq),
    UNIQUE (cluster, session_id, id),
    FOREIGN KEY (cluster, session_id) REFERENCES assistant_sessions (cluster, id) ON DELETE CASCADE
);

CREATE INDEX IF NOT EXISTS assistant_items_compaction
    ON assistant_items (cluster, session_id, seq DESC)
    WHERE type = 'compaction';

CREATE TABLE IF NOT EXISTS assistant_events (
    cluster    text        NOT NULL,
    session_id text        NOT NULL,
    seq        bigint      NOT NULL,
    turn_id    text        NOT NULL DEFAULT '',
    item_id    text        NOT NULL DEFAULT '',
    type       text        NOT NULL,
    data       jsonb,
    created_at timestamptz NOT NULL,
    PRIMARY KEY (cluster, session_id, seq),
    FOREIGN KEY (cluster, session_id) REFERENCES assistant_sessions (cluster, id) ON DELETE CASCADE
);

CREATE INDEX IF NOT EXISTS assistant_events_transient
    ON assistant_events (cluster, session_id, item_id)
    WHERE type IN ('item.delta', 'item.updated');

CREATE INDEX IF NOT EXISTS assistant_events_session_meta
    ON assistant_events (cluster, session_id, type, seq DESC)
    WHERE type IN ('x.agents.available_commands', 'x.agents.config_options', 'x.agents.context_usage');

DROP INDEX IF EXISTS assistant_events_deltas;

CREATE TABLE IF NOT EXISTS assistant_tool_calls (
    cluster     text        NOT NULL,
    turn_id     text        NOT NULL,
    call_id     text        NOT NULL,
    tool        text        NOT NULL,
    effect      text        NOT NULL,
    args        jsonb       NOT NULL,
    args_digest text        NOT NULL,
    state       text        NOT NULL,
    attempts    integer     NOT NULL,
    -- text, not jsonb: the result is replayed to the model byte for byte.
    result      text        NOT NULL DEFAULT '',
    error       text        NOT NULL DEFAULT '',
    duration_ms bigint      NOT NULL DEFAULT 0,
    created_at  timestamptz NOT NULL,
    settled_at  timestamptz,
    PRIMARY KEY (cluster, turn_id, call_id),
    FOREIGN KEY (cluster, turn_id) REFERENCES assistant_turns (cluster, id) ON DELETE CASCADE
);

CREATE TABLE IF NOT EXISTS assistant_requests (
    cluster     text        NOT NULL,
    id          text        NOT NULL,
    session_id  text        NOT NULL,
    turn_id     text        NOT NULL,
    owner_kind  text        NOT NULL,
    owner_name  text        NOT NULL,
    owner_uid   text        NOT NULL,
    kind        text        NOT NULL,
    call_id     text        NOT NULL DEFAULT '',
    prompt      text        NOT NULL DEFAULT '',
    payload     jsonb,
    state       text        NOT NULL,
    response    jsonb,
    resolved_by text        NOT NULL DEFAULT '',
    created_at  timestamptz NOT NULL,
    resolved_at timestamptz,
    PRIMARY KEY (cluster, id),
    FOREIGN KEY (cluster, session_id) REFERENCES assistant_sessions (cluster, id) ON DELETE CASCADE
);

CREATE INDEX IF NOT EXISTS assistant_requests_owner
    ON assistant_requests (cluster, owner_kind, owner_name, owner_uid, state, created_at);

CREATE INDEX IF NOT EXISTS assistant_requests_session_pending
    ON assistant_requests (cluster, session_id)
    WHERE state = 'pending';

-- Attachments deliberately have no foreign key to their session: deleting a
-- session leaves them behind for DeleteExpiredAttachments, which hands them
-- back so the blobs they point at are deleted too.
CREATE TABLE IF NOT EXISTS assistant_attachments (
    cluster    text        NOT NULL,
    id         text        NOT NULL,
    owner_kind text        NOT NULL,
    owner_name text        NOT NULL,
    owner_uid  text        NOT NULL,
    created_by text        NOT NULL,
    media_type text        NOT NULL,
    size       bigint      NOT NULL,
    sha256     text        NOT NULL,
    blob_ref   text        NOT NULL,
    session_id text        NOT NULL DEFAULT '',
    turn_id    text        NOT NULL DEFAULT '',
    expires_at timestamptz,
    created_at timestamptz NOT NULL,
    PRIMARY KEY (cluster, id)
);

-- The name a file was uploaded under, a label only.
ALTER TABLE assistant_attachments ADD COLUMN IF NOT EXISTS filename text NOT NULL DEFAULT '';

CREATE INDEX IF NOT EXISTS assistant_attachments_expiry
    ON assistant_attachments (expires_at)
    WHERE expires_at IS NOT NULL;

CREATE INDEX IF NOT EXISTS assistant_attachments_session
    ON assistant_attachments (cluster, session_id)
    WHERE session_id <> '';

-- A turn created, or one whose status changed, is announced on
-- assistant_turns (TurnsNotifyChannel) with the coordinates a watcher maps
-- it by: whoever wrote it, on whichever replica. NOTIFY is delivered on
-- commit.
CREATE OR REPLACE FUNCTION assistant_turns_notify() RETURNS trigger AS $$
BEGIN
    IF TG_OP = 'INSERT' OR NEW.status IS DISTINCT FROM OLD.status THEN
        PERFORM pg_notify('assistant_turns', json_build_object(
            'cluster', NEW.cluster, 'id', NEW.id, 'session', NEW.session_id,
            'request', COALESCE(NEW.client_request_id, ''), 'status', NEW.status)::text);
    END IF;
    RETURN NEW;
END;
$$ LANGUAGE plpgsql;

DROP TRIGGER IF EXISTS assistant_turns_notify ON assistant_turns;
CREATE TRIGGER assistant_turns_notify AFTER INSERT OR UPDATE OF status ON assistant_turns
    FOR EACH ROW EXECUTE FUNCTION assistant_turns_notify();

-- Full-text search indexes for session titles and user/agent message content.
-- regexp_replace splits URLs, file paths, and punctuation into standalone
-- tokens so queries like "1446" or "ThreadsWorkspace" match with zero
-- Postgres extensions.
CREATE INDEX IF NOT EXISTS assistant_sessions_title_search
    ON assistant_sessions USING gin (to_tsvector('simple', regexp_replace(left(title, 4096), '[^[:alnum:]]+', ' ', 'g')));

CREATE INDEX IF NOT EXISTS assistant_items_content_search
    ON assistant_items USING gin (to_tsvector('simple', regexp_replace(left(content, 200000), '[^[:alnum:]]+', ' ', 'g')))
    WHERE type IN ('user_message', 'agent_message') AND content <> '';
