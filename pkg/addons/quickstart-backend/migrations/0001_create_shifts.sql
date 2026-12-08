-- The planned shifts of every Rota of every workspace that bound the add-on:
-- derived from each Rota's spec by the reconciler, read by the backend
-- endpoints across all of a workspace's Rotas. Every table has a workspace
-- column: the SDK scopes each statement to the workspace it is made for
-- (sdk/database).
CREATE TABLE shifts (
    workspace text NOT NULL,
    -- The Rota's uid: the reconciler replaces a Rota's shifts by it, and a
    -- Rota deleted and created again under its name is another Rota.
    rota_uid text NOT NULL,
    -- The Rota's name, which the endpoints answer with and filter by.
    rota text NOT NULL,
    person text NOT NULL,
    starts_at timestamptz NOT NULL,
    ends_at timestamptz NOT NULL CHECK (ends_at > starts_at),
    PRIMARY KEY (workspace, rota_uid, starts_at)
);

-- Who is on call at a time, and the shifts in a window: by time.
CREATE INDEX shifts_by_time ON shifts (workspace, starts_at, ends_at);
-- A person's shifts.
CREATE INDEX shifts_by_person ON shifts (workspace, person, starts_at);
