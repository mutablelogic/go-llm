// Package sqlite is a store of the registry's sessions in a SQLite database,
// which is created when it doesn't exist, or in memory, of sqlite.Memory,
// such as for tests. A session's messages are rows of their own, so a
// session is listed without reading them, and a session which is stored
// again only writes the messages which changed, such as those added.
package sqlite

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"strings"
	"time"
	"uuid"

	// Packages
	otel "github.com/mutablelogic/go-client/pkg/otel"
	llm "github.com/mutablelogic/go-llm"
	providerschema "github.com/mutablelogic/go-llm/provider/schema"
	schema "github.com/mutablelogic/go-llm/registry/schema"
	session "github.com/mutablelogic/go-llm/session"
	store "github.com/mutablelogic/go-llm/session/sqlite/schema"
	eventschema "github.com/mutablelogic/go-server/broadcaster/schema"
	types "github.com/mutablelogic/go-server/pkg/types"
	sqlite "github.com/mutablelogic/go-sqlite"
	ncruces "github.com/mutablelogic/go-sqlite/ncruces"
	attribute "go.opentelemetry.io/otel/attribute"
	trace "go.opentelemetry.io/otel/trace"
)

///////////////////////////////////////////////////////////////////////////////
// TYPES

// Store is a store of sessions in a SQLite database
type Store struct {
	conn    sqlite.PoolConn // The pool's connection, with the schema's queries
	queries *sqlite.Queries
	tracer  trace.Tracer
}

// Opt is an option of the store
type Opt func(*Store) error

var _ session.Store = (*Store)(nil)

///////////////////////////////////////////////////////////////////////////////
// LIFECYCLE

// New returns a store of the path of its database file, such as
// /data/llm/llm.db, or sqlite.Memory, which is created when it doesn't
// exist, with its schema
func New(ctx context.Context, path string, opts ...Opt) (_ *Store, err error) {
	self := new(Store)
	for _, opt := range opts {
		if err := opt(self); err != nil {
			return nil, err
		}
	}
	if strings.TrimSpace(path) == "" {
		return nil, llm.ErrBadParameter.With("the session store needs its path")
	}

	// Trace opening it, and creating its schema
	ctx, end := otel.StartSpan(self.tracer, ctx, "session.sqlite.New", attribute.String("arg.path", path))
	defer func() { end(err) }()

	// The database, and its journals, are only the user's, as they're the
	// conversations
	if err := ownerOnly(path); err != nil {
		return nil, err
	}

	// Open the database, whose queries aren't traced, as their arguments
	// are the conversations
	pool, err := ncruces.Open(ctx, path)
	if err != nil {
		return nil, storeErr(err)
	}

	// Create its schema, and bind its queries
	queries, err := store.NewQueries()
	if err != nil {
		return nil, errors.Join(err, pool.Close())
	} else if err := store.Create(ctx, pool); err != nil {
		return nil, errors.Join(storeErr(err), pool.Close())
	} else if err := ownerOnly(path); err != nil {
		return nil, errors.Join(err, pool.Close())
	}
	self.conn = pool.WithQueries(queries).(sqlite.PoolConn)
	self.queries = queries
	return self, nil
}

// WithTracer traces the store's methods, but not their queries, whose
// arguments are the conversations
func WithTracer(tracer trace.Tracer) Opt {
	return func(s *Store) error {
		s.tracer = tracer
		return nil
	}
}

// Close closes the database
func (self *Store) Close() error {
	return self.conn.Close()
}

///////////////////////////////////////////////////////////////////////////////
// PUBLIC METHODS

// Create creates a session with the settings, and no messages, with the
// identifier, or a new one, which is a version 7 UUID, so they're in the
// order they're created, when it's the nil UUID,
// and a serial of one, and returns it. Returns ErrConflict when there's a
// session with the identifier.
func (self *Store) Create(ctx context.Context, id uuid.UUID, meta schema.SessionMeta) (_ schema.Session, err error) {
	ctx, end := self.span(ctx, "Create", attribute.String("arg.id", id.String()))
	defer func() { end(err) }()
	if id == uuid.Nil() {
		id = uuid.NewV7()
	}
	now := time.Now().UTC()
	var result store.SessionList
	if err := self.conn.Insert(ctx, &result, store.SessionInsert{ID: id, Serial: 1, Created: now, Modified: now, SessionMeta: meta}); errors.Is(err, sqlite.ErrConflict) {
		return schema.Session{}, llm.ErrConflict.Withf("session %q exists", id)
	} else if err != nil {
		return schema.Session{}, storeErr(err)
	}
	return result.Body[0], nil
}

// Get returns the session with the identifier, with its messages. Returns
// ErrNotFound when there's none.
func (self *Store) Get(ctx context.Context, id uuid.UUID) (_ schema.Session, err error) {
	ctx, end := self.span(ctx, "Get", attribute.String("arg.id", id.String()))
	defer func() { end(err) }()
	var result store.Session
	if err := self.conn.List(ctx, &result, store.SessionMessages(id)); err != nil {
		return schema.Session{}, storeErr(err)
	} else if !result.Found {
		return schema.Session{}, llm.ErrNotFound.Withf("session %q", id)
	}
	return result.Session, nil
}

// Exists returns nil when the session with the identifier exists, or
// ErrNotFound when there's none, without reading its messages
func (self *Store) Exists(ctx context.Context, id uuid.UUID) (err error) {
	ctx, end := self.span(ctx, "Exists", attribute.String("arg.id", id.String()))
	defer func() { end(err) }()
	var result store.SessionList
	return sessionErr(self.conn.Get(ctx, &result, store.SessionID(id)), id)
}

// ListMessages returns the session's messages which the request selects,
// as session.Messages does, reading only those which are returned. Returns
// ErrNotFound when there's no session.
func (self *Store) ListMessages(ctx context.Context, id uuid.UUID, req schema.MessageListRequest) (_ schema.MessageList, err error) {
	ctx, end := self.span(ctx, "ListMessages", attribute.String("arg.id", id.String()), attribute.String("arg.req", req.String()))
	defer func() { end(err) }()

	// What's counted, and read, is of one transaction, so they're of the
	// same messages
	list := schema.MessageList{MessageListRequest: req}
	if err := self.conn.Tx(ctx, func(conn sqlite.Conn) error {
		var existing store.SessionList
		if err := conn.Get(ctx, &existing, store.SessionID(id)); err != nil {
			return sessionErr(err, id)
		}
		page := store.MessagePage{Session: id, Role: req.Role}
		if req.Context {
			var from store.Count
			if err := conn.Get(ctx, &from, store.MessageContext(id)); err != nil {
				return err
			}
			page.From = int(from)
		}
		var count store.Count
		if err := conn.Get(ctx, &count, page); err != nil {
			return err
		}
		list.Count = uint(count)
		list.Offset = session.Offset(req.Offset, list.Count)
		page.Offset, page.Limit = list.Offset, req.Limit
		var body store.Messages
		if err := conn.List(ctx, &body, page); err != nil {
			return err
		}
		list.Body = body
		return nil
	}); err != nil {
		return schema.MessageList{}, storeErr(err)
	}
	if list.Body == nil {
		list.Body = []providerschema.Message{}
	}
	return list, nil
}

// List returns the sessions, without their messages, most recently modified
// first, from the request's offset, and at most its limit of them, and how
// many there are
func (self *Store) List(ctx context.Context, req schema.SessionListRequest) (_ schema.SessionList, err error) {
	ctx, end := self.span(ctx, "List", attribute.String("arg.req", types.Stringify(req)))
	defer func() { end(err) }()
	result := store.SessionList{SessionListRequest: req}
	if err := self.conn.List(ctx, &result, store.SessionListRequest(req)); err != nil {
		return schema.SessionList{}, storeErr(err)
	}
	return schema.SessionList(result), nil
}

// Put replaces the session with its identifier, when its serial is that
// session's, and returns it, with its serial one more, and when it was
// modified, keeping when it was created. Only the messages which changed
// are written, from the first which isn't as it's stored. Returns
// ErrNotFound when there's none, and ErrConflict when its serial isn't the
// session's.
func (self *Store) Put(ctx context.Context, s schema.Session) (_ schema.Session, err error) {
	ctx, end := self.span(ctx, "Put", attribute.String("arg.id", s.ID.String()), attribute.Int64("arg.serial", int64(s.Serial)))
	defer func() { end(err) }()

	// The messages, as they're stored, before the database is written
	messages, err := encode(s.Messages)
	if err != nil {
		return schema.Session{}, err
	}

	var result store.SessionList
	if err := self.conn.Tx(ctx, func(conn sqlite.Conn) error {
		if err := conn.Update(ctx, &result, store.SessionSerial{ID: s.ID, Serial: s.Serial}, store.SessionUpdate{Session: s, Modified: time.Now().UTC()}); errors.Is(err, sqlite.ErrNotFound) {
			return self.serialErr(ctx, conn, s.ID, s.Serial)
		} else if err != nil {
			return err
		}
		return self.writeMessages(ctx, conn, s.ID, messages)
	}); err != nil {
		return schema.Session{}, storeErr(err)
	}

	// What's stored is what was put, of its new serial, and when it was
	// modified, so its messages aren't read again. They're the caller's, as
	// the store keeps nothing of them but the database.
	stored := result.Body[0]
	stored.Messages = s.Messages
	return stored, nil
}

// Delete deletes the session with the identifier, and its messages, when
// the serial is its serial, or does nothing when there's none. Returns
// ErrConflict when the serial isn't its serial.
func (self *Store) Delete(ctx context.Context, id uuid.UUID, serial uint64) (err error) {
	ctx, end := self.span(ctx, "Delete", attribute.String("arg.id", id.String()), attribute.Int64("arg.serial", int64(serial)))
	defer func() { end(err) }()
	return storeErr(self.conn.Tx(ctx, func(conn sqlite.Conn) error {
		var result store.SessionList
		if err := conn.Delete(ctx, &result, store.SessionSerial{ID: id, Serial: serial}); errors.Is(err, sqlite.ErrNotFound) {
			if err := self.serialErr(ctx, conn, id, serial); !errors.Is(err, llm.ErrNotFound) {
				return err
			}
			return nil
		} else {
			return err
		}
	}))
}

// Import creates the session as it is, with its identifier, serial, times,
// and messages, such as one which is moved from another store. Returns
// ErrConflict when there's a session with the identifier.
func (self *Store) Import(ctx context.Context, s schema.Session) (err error) {
	ctx, end := self.span(ctx, "Import", attribute.String("arg.id", s.ID.String()))
	defer func() { end(err) }()
	messages, err := encode(s.Messages)
	if err != nil {
		return err
	}
	return storeErr(self.conn.Tx(ctx, func(conn sqlite.Conn) error {
		var result store.SessionList
		if err := conn.Insert(ctx, &result, store.SessionInsert(s)); errors.Is(err, sqlite.ErrConflict) {
			return llm.ErrConflict.Withf("session %q exists", s.ID)
		} else if err != nil {
			return err
		}
		return self.writeMessages(ctx, conn, s.ID, messages)
	}))
}

// Watch sends no events, as only the server changes the sessions, until the
// context is cancelled, when the returned channel is sent nil
func (self *Store) Watch(ctx context.Context, ch chan<- eventschema.Change) (<-chan error, error) {
	if ch == nil {
		return nil, llm.ErrBadParameter.With("missing channel")
	}
	done := make(chan error, 1)
	go func() {
		<-ctx.Done()
		done <- nil
	}()
	return done, nil
}

///////////////////////////////////////////////////////////////////////////////
// PRIVATE METHODS

// span starts a span of a method of the store, such as session.sqlite.Get,
// with its arguments
func (self *Store) span(ctx context.Context, method string, attrs ...attribute.KeyValue) (context.Context, func(error)) {
	return otel.StartSpan(self.tracer, ctx, "session.sqlite."+method, attrs...)
}

// serialErr returns ErrNotFound when there's no session with the
// identifier, or ErrConflict, as it isn't at the serial
func (self *Store) serialErr(ctx context.Context, conn sqlite.Conn, id uuid.UUID, serial uint64) error {
	var existing store.SessionList
	if err := conn.Get(ctx, &existing, store.SessionID(id)); err != nil {
		return sessionErr(err, id)
	}
	return llm.ErrConflict.Withf("session %q is at serial %d, not %d", id, existing.Body[0].Serial, serial)
}

// writeMessages writes the session's messages, from the first whose hash
// isn't that of the message which is stored, and removes those after them
func (self *Store) writeMessages(ctx context.Context, conn sqlite.Conn, id uuid.UUID, messages []encoded) error {
	var hashes store.Hashes
	if err := conn.List(ctx, &hashes, store.MessageHashes(id)); err != nil {
		return err
	}
	from := 0
	for from < len(messages) && from < len(hashes) && string(messages[from].hash) == string(hashes[from]) {
		from++
	}
	if from < len(hashes) {
		if err := conn.With("session", id.String(), "from", from).Exec(ctx, self.queries.Query("message.truncate")); err != nil {
			return err
		}
	}
	for seq := from; seq < len(messages); seq++ {
		if err := conn.With("session", id.String(), "seq", seq, "hash", messages[seq].hash, "message", messages[seq].json, "role", messages[seq].role, "summarized", messages[seq].summarized).Exec(ctx, self.queries.Query("message.create")); err != nil {
			return err
		}
	}
	return nil
}

///////////////////////////////////////////////////////////////////////////////
// PRIVATE FUNCTIONS

// ownerOnly makes the database of the path, which is created, empty, when
// it doesn't exist, and its journals, which exist, readable and writable
// only by the user. It's called before the database is opened, and once its
// schema is created, as the journals, which SQLite creates as it's written,
// aren't given the database's permissions. They're kept until the store is
// closed, as its connection which writes is. A database in memory has no
// file.
func ownerOnly(path string) error {
	if path == sqlite.Memory || strings.HasPrefix(path, "file:") {
		return nil
	}
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return err
	} else if err := f.Close(); err != nil {
		return err
	}
	for _, name := range []string{path, path + "-wal", path + "-shm", path + "-journal"} {
		if err := os.Chmod(name, 0o600); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	}
	return nil
}

// encoded is a message as it's stored: as JSON, and its hash
type encoded struct {
	json       string
	hash       []byte
	role       string
	summarized bool
}

// encode returns the messages as they're stored
func encode(messages []providerschema.Message) ([]encoded, error) {
	result := make([]encoded, 0, len(messages))
	for _, message := range messages {
		data, err := json.Marshal(message)
		if err != nil {
			return nil, err
		}
		hash := sha256.Sum256(data)
		result = append(result, encoded{json: string(data), hash: hash[:], role: message.Role(), summarized: session.Summarized(message)})
	}
	return result, nil
}

// sessionErr returns ErrNotFound, of the session, when there's no row, or
// the store's error
func sessionErr(err error, id uuid.UUID) error {
	if errors.Is(err, sqlite.ErrNotFound) {
		return llm.ErrNotFound.Withf("session %q", id)
	}
	return storeErr(err)
}

// storeErr returns the error of the database as go-llm's, of its kind, such
// as ErrNotFound, or ErrConflict
func storeErr(err error) error {
	var llmErr llm.Err
	switch {
	case err == nil:
		return nil
	case errors.As(err, &llmErr), errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		return err
	case errors.Is(err, sqlite.ErrNotFound):
		return llm.ErrNotFound.With(err.Error())
	case errors.Is(err, sqlite.ErrConflict):
		return llm.ErrConflict.With(err.Error())
	case errors.Is(err, sqlite.ErrBadParameter):
		return llm.ErrBadParameter.With(err.Error())
	case errors.Is(err, sqlite.ErrNotAvailable):
		return llm.ErrServiceUnavailable.With(err.Error())
	}
	return llm.ErrInternalServerError.With(err.Error())
}
