-- The agents store's schema. It is applied as a whole on every start, under
-- an advisory lock, so every statement is idempotent. There is no version
-- ladder: a change to this file is a new statement that is safe to re-run,
-- or a reset of a development database.
--
-- Every key starts with cluster, the kcp logical cluster that is the tenant.

CREATE TABLE IF NOT EXISTS agents_memories (
    cluster     text        NOT NULL,
    agent_uid   text        NOT NULL,
    id          text        NOT NULL,
    title       text        NOT NULL DEFAULT '',
    body        text        NOT NULL,
    created_at  timestamptz NOT NULL,
    updated_at  timestamptz NOT NULL,
    PRIMARY KEY (cluster, agent_uid, id)
);

CREATE INDEX IF NOT EXISTS agents_memories_recent
    ON agents_memories (cluster, agent_uid, updated_at DESC);

-- seq orders a webhook's deliveries; received_at alone ties within a burst.
CREATE TABLE IF NOT EXISTS agents_webhook_deliveries (
    seq            bigserial   NOT NULL,
    cluster        text        NOT NULL,
    webhook_uid    text        NOT NULL,
    id             text        NOT NULL,
    webhook_name   text        NOT NULL,
    delivery_id    text        NOT NULL DEFAULT '',
    received_at    timestamptz NOT NULL,
    outcome        text        NOT NULL,
    reason         text        NOT NULL DEFAULT '',
    event_type     text        NOT NULL DEFAULT '',
    action         text        NOT NULL DEFAULT '',
    repository     text        NOT NULL DEFAULT '',
    content_type   text        NOT NULL DEFAULT '',
    headers        jsonb,
    body           text        NOT NULL DEFAULT '',
    body_truncated boolean     NOT NULL DEFAULT false,
    replay_of      text        NOT NULL DEFAULT '',
    routes         jsonb       NOT NULL,
    PRIMARY KEY (cluster, webhook_uid, id)
);

CREATE INDEX IF NOT EXISTS agents_webhook_deliveries_recent
    ON agents_webhook_deliveries (cluster, webhook_uid, seq DESC);

CREATE TABLE IF NOT EXISTS agents_run_inputs (
    cluster     text        NOT NULL,
    run         text        NOT NULL,
    input       text        NOT NULL,
    created_at  timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (cluster, run)
);

-- What a run call asked beyond the input (the answer's schema, a callback
-- and its signing secret), kept until the run ends.
CREATE TABLE IF NOT EXISTS agents_run_options (
    cluster     text        NOT NULL,
    run         text        NOT NULL,
    options     text        NOT NULL,
    created_at  timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (cluster, run)
);

CREATE TABLE IF NOT EXISTS agents_channel_sessions (
    cluster     text        NOT NULL,
    channel     text        NOT NULL,
    chat        text        NOT NULL,
    session_id  text        NOT NULL,
    updated_at  timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (cluster, channel, chat)
);

-- A delivery is recorded pending, as it arrived, and settled by the webhook's
-- reconciler once it has fanned it out to Runs.
ALTER TABLE agents_webhook_deliveries ADD COLUMN IF NOT EXISTS pending boolean NOT NULL DEFAULT false;
-- The one Trigger a replay is fed to; empty is every routed Trigger.
ALTER TABLE agents_webhook_deliveries ADD COLUMN IF NOT EXISTS replay_trigger text NOT NULL DEFAULT '';

CREATE INDEX IF NOT EXISTS agents_webhook_deliveries_pending
    ON agents_webhook_deliveries (cluster, webhook_uid, seq)
    WHERE pending;

-- A chat command a channel acted on, by the channel's UID (the channel
-- column) and the service's message id, so a redelivery does not act twice.
-- Messages that become Runs are deduplicated by the Run's name instead.
-- Marks older than store.CommandRetention are pruned on every insert.
CREATE TABLE IF NOT EXISTS agents_channel_inbound (
    cluster     text        NOT NULL,
    channel     text        NOT NULL,
    id          text        NOT NULL,
    received_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (cluster, channel, id)
);

CREATE INDEX IF NOT EXISTS agents_channel_inbound_age
    ON agents_channel_inbound (cluster, received_at);

-- Per-user private memory notes: empty owner_user is shared workspace memory;
-- non-empty owner_user belongs to that user alone.
ALTER TABLE agents_memories ADD COLUMN IF NOT EXISTS owner_user text NOT NULL DEFAULT '';

CREATE INDEX IF NOT EXISTS agents_memories_owner_recent
    ON agents_memories (cluster, agent_uid, owner_user, updated_at DESC);

CREATE TABLE IF NOT EXISTS agents_delegation_grants (
    cluster           text        NOT NULL,
    grantee           text        NOT NULL,
    parent_agent      text        NOT NULL,
    parent_session_id text        NOT NULL,
    owner             text        NOT NULL,
    created_at        timestamptz NOT NULL DEFAULT now(),
    expires_at        timestamptz NOT NULL DEFAULT now() + interval '24 hours',
    PRIMARY KEY (cluster, grantee, parent_agent, parent_session_id, owner)
);

ALTER TABLE agents_delegation_grants ADD COLUMN IF NOT EXISTS expires_at timestamptz NOT NULL DEFAULT now() + interval '24 hours';

CREATE INDEX IF NOT EXISTS agents_delegation_grants_session
    ON agents_delegation_grants (cluster, parent_agent, parent_session_id);

CREATE TABLE IF NOT EXISTS agents_session_pull_requests (
    cluster        text        NOT NULL,
    agent_name     text        NOT NULL,
    session_id     text        NOT NULL,
    pr_key         text        NOT NULL,
    url            text        NOT NULL,
    provider       text        NOT NULL,
    host           text        NOT NULL,
    owner          text        NOT NULL,
    repo           text        NOT NULL,
    pr_number      integer     NOT NULL,
    title          text        NOT NULL DEFAULT '',
    title_priority smallint    NOT NULL DEFAULT 0,
    state          text        NOT NULL DEFAULT '',
    source         text        NOT NULL DEFAULT '',
    last_seen_seq  bigint      NOT NULL DEFAULT 0,
    dismissed      boolean     NOT NULL DEFAULT false,
    updated_at     timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (cluster, agent_name, session_id, pr_key)
);

CREATE INDEX IF NOT EXISTS agents_session_pull_requests_session
    ON agents_session_pull_requests (cluster, agent_name, session_id, last_seen_seq DESC, updated_at DESC)
    WHERE NOT dismissed;
