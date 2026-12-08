-- The signatures of every Guestbook of every workspace that bound the
-- add-on. Every table has a workspace column: the SDK scopes each statement
-- to the workspace it is made for (sdk/database).
CREATE TABLE entries (
    workspace text NOT NULL,
    -- The Guestbook's uid: a book deleted and created again under its name
    -- is another book, and the reconciler deletes a book's rows by it.
    guestbook_uid text NOT NULL,
    id bigserial NOT NULL,
    -- Who signed, as kcp named them to the add-on.
    author text NOT NULL,
    message text NOT NULL CHECK (char_length(message) BETWEEN 1 AND 500),
    created_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (workspace, id)
);

-- The entries verb reads a book's newest entries first, a page at a time.
CREATE INDEX entries_by_guestbook ON entries (workspace, guestbook_uid, id DESC);
