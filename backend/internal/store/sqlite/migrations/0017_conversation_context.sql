-- the selection a conversation was started about (issue #29): the files and
-- folders of the user's personal drive as oCIS reported them at creation,
-- in the order given. Written once with the conversation, never updated.
-- Paths and names are untrusted.
CREATE TABLE conversation_items (
    conversation_id TEXT    NOT NULL REFERENCES conversations(id) ON DELETE CASCADE,
    user_id         TEXT    NOT NULL,
    pos             INTEGER NOT NULL,
    path            TEXT    NOT NULL,
    file_id         TEXT    NOT NULL,
    type            TEXT    NOT NULL CHECK (type IN ('file', 'folder')),
    name            TEXT    NOT NULL,
    size            INTEGER CHECK (size >= 0), -- bytes; NULL for a folder (oCIS reports no size)
    mtime           INTEGER,                   -- unix ms; NULL when oCIS reported none
    PRIMARY KEY (conversation_id, pos)
);

-- GET /conversations?file_id=: the user's conversations holding a file id
CREATE INDEX conversation_items_file ON conversation_items(user_id, file_id, conversation_id);
