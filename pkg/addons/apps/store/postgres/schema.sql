-- The apps store's schema. It is applied as a whole on every start, under an
-- advisory lock, so every statement is idempotent. There is no version
-- ladder: a change to this file is a new statement that is safe to re-run,
-- or a reset of a development database.
--
-- Every key starts with cluster, the kcp logical cluster that is the tenant,
-- then the project's name and its incarnation.

CREATE TABLE IF NOT EXISTS apps_project_thumbnails (
    cluster          text        NOT NULL,
    project_name     text        NOT NULL,
    project_uid      text        NOT NULL,
    preview_revision bigint      NOT NULL CHECK (preview_revision > 0),
    variant          text        NOT NULL,
    content_type     text        NOT NULL CHECK (content_type IN ('image/png', 'image/jpeg')),
    sha256           text        NOT NULL,
    image            bytea       NOT NULL,
    captured_at      timestamptz NOT NULL,
    PRIMARY KEY (cluster, project_name, project_uid)
);
