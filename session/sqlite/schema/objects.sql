-- schema.session
-- The sessions, without their messages, with their settings, and usage, as
-- JSON, and their times, in nanoseconds since 1970, so they're sorted as
-- numbers
CREATE TABLE IF NOT EXISTS session (
  id          TEXT PRIMARY KEY,
  serial      INTEGER NOT NULL,            -- changed each time it's stored
  created_at  INTEGER NOT NULL,
  modified_at INTEGER NOT NULL,
  meta        TEXT NOT NULL,               -- its settings, as JSON
  forgotten   INTEGER NOT NULL DEFAULT 0,  -- how many times its messages were forgotten
  usage       TEXT NOT NULL                -- its usage, as JSON
);

-- schema.session_modified
CREATE INDEX IF NOT EXISTS session_modified ON session (modified_at DESC, id);

-- schema.message
-- The messages of the sessions, in their order, with the hash of each, as
-- JSON, so a session which is stored again only writes those which changed,
-- which are deleted with their session, and what's listed of them, so a page
-- of them is read without the others
CREATE TABLE IF NOT EXISTS message (
  session    TEXT NOT NULL REFERENCES session (id) ON DELETE CASCADE,
  seq        INTEGER NOT NULL,              -- its position, from zero
  hash       BLOB NOT NULL,                 -- the SHA-256 of the message
  message    TEXT NOT NULL,                 -- the message, as JSON
  role       TEXT NOT NULL DEFAULT 'user',  -- its role, which is user when it has none
  summarized BOOLEAN NOT NULL DEFAULT 0,    -- whether it's a marker whose summary was written, which the context starts at
  PRIMARY KEY (session, seq)
);

-- schema.message_role
CREATE INDEX IF NOT EXISTS message_role ON message (session, role, seq);

-- schema.message_summarized
CREATE INDEX IF NOT EXISTS message_summarized ON message (session, seq) WHERE summarized;
