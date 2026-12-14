-- session.create
INSERT INTO session (id, serial, created_at, modified_at, meta, forgotten, usage)
VALUES (@id, @serial, @created, @modified, @meta, @forgotten, @usage)
RETURNING id, serial, created_at, modified_at, meta, forgotten, usage;

-- session.get
SELECT id, serial, created_at, modified_at, meta, forgotten, usage FROM session WHERE id = @id;

-- session.get_messages
-- A session, and each of its messages, in their order, in one statement, so
-- they're of the same serial, or one row, without a message, when it has none
SELECT session.id, session.serial, session.created_at, session.modified_at, session.meta, session.forgotten, session.usage, message.message
FROM session LEFT JOIN message ON message.session = session.id
WHERE session.id = @id
ORDER BY message.seq

-- session.list
-- The sessions, most recently modified first
SELECT id, serial, created_at, modified_at, meta, forgotten, usage FROM session
ORDER BY modified_at DESC, id

-- session.update
-- A session, as it was last seen, of its serial, which is one more
UPDATE session SET
  serial = serial + 1,
  modified_at = @modified,
  meta = @meta,
  forgotten = @forgotten,
  usage = @usage
WHERE id = @id AND serial = @serial
RETURNING id, serial, created_at, modified_at, meta, forgotten, usage;

-- session.delete
-- A session, as it was last seen, of its serial, and its messages, which
-- cascade
DELETE FROM session WHERE id = @id AND serial = @serial
RETURNING id, serial, created_at, modified_at, meta, forgotten, usage;

-- message.hashes
-- The hashes of a session's messages, in their order
SELECT seq, hash FROM message WHERE session = @session ORDER BY seq

-- message.create
INSERT INTO message (session, seq, hash, message, role, summarized) VALUES (@session, @seq, @hash, @message, @role, @summarized);

-- message.truncate
-- A session's messages, from the position
DELETE FROM message WHERE session = @session AND seq >= @from;

-- message.list
-- A session's messages, of the role, when there's one, and of its context,
-- when it's asked for, which starts at its last marker whose summary was
-- written, or its first message, in their order, which are counted, and
-- read, in one statement, so they're of the same messages
SELECT message FROM message
WHERE session = @session AND (@role = '' OR role = @role)
  AND seq >= CASE WHEN @context THEN (SELECT coalesce(max(seq), 0) FROM message WHERE session = @session AND summarized) ELSE 0 END
ORDER BY seq