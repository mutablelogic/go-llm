package schema

import (
	"encoding/json"
	"fmt"
	"time"
	"uuid"

	// Packages
	llm "github.com/mutablelogic/go-llm"
	providerschema "github.com/mutablelogic/go-llm/provider/schema"
	schema "github.com/mutablelogic/go-llm/registry/schema"
	sqlite "github.com/mutablelogic/go-sqlite"
)

///////////////////////////////////////////////////////////////////////////////
// TYPES

// SessionID selects a session, by its identifier, which is got, without its
// messages
type SessionID uuid.UUID

// SessionMessages selects a session, by its identifier, with its messages,
// which are listed, as a row of each
type SessionMessages uuid.UUID

// SessionSerial selects a session as it was last seen, of its serial, which
// is updated, or deleted
type SessionSerial struct {
	ID     uuid.UUID
	Serial uint64
}

// SessionInsert is a session which is created, without its messages
type SessionInsert schema.Session

// SessionUpdate is what's changed of a session, without its messages, and
// when it's modified
type SessionUpdate struct {
	schema.Session
	Modified time.Time
}

// SessionListRequest selects the sessions which are listed
type SessionListRequest schema.SessionListRequest

// SessionList is the sessions which are read, without their messages, of a
// list, or one, of a get, a create, an update, or a delete
type SessionList schema.SessionList

// Session is a session which is read, with its messages, of
// SessionMessages, which has none, when it isn't found
type Session struct {
	schema.Session
	Found bool
}

// MessageHashes selects the hashes of a session's messages, which are
// listed, in their order
type MessageHashes uuid.UUID

// Hashes is the hashes of a session's messages, in their order
type Hashes [][]byte

///////////////////////////////////////////////////////////////////////////////
// SELECTORS

func (id SessionID) Select(bind *sqlite.Bind, op sqlite.Op) (string, error) {
	bind.Set("id", uuid.UUID(id).String())
	switch op {
	case sqlite.Get:
		return bind.Query("session.get"), nil
	}
	return "", sqlite.ErrNotImplemented.Withf("session: %v", op)
}

func (id SessionMessages) Select(bind *sqlite.Bind, op sqlite.Op) (string, error) {
	bind.Set("id", uuid.UUID(id).String())
	switch op {
	case sqlite.List:
		return bind.Query("session.get_messages"), nil
	}
	return "", sqlite.ErrNotImplemented.Withf("session messages: %v", op)
}

func (s SessionSerial) Select(bind *sqlite.Bind, op sqlite.Op) (string, error) {
	bind.Set("id", s.ID.String())
	bind.Set("serial", s.Serial)
	switch op {
	case sqlite.Update:
		return bind.Query("session.update"), nil
	case sqlite.Delete:
		return bind.Query("session.delete"), nil
	}
	return "", sqlite.ErrNotImplemented.Withf("session serial: %v", op)
}

func (req SessionListRequest) Select(bind *sqlite.Bind, op sqlite.Op) (string, error) {
	if op != sqlite.List {
		return "", sqlite.ErrNotImplemented.Withf("sessions: %v", op)
	}

	// All of them, from the offset, when there's no limit
	switch {
	case req.Limit != nil:
		bind.Set("offsetlimit", fmt.Sprintf("LIMIT %d OFFSET %d", *req.Limit, req.Offset))
	case req.Offset > 0:
		bind.Set("offsetlimit", fmt.Sprintf("LIMIT -1 OFFSET %d", req.Offset))
	}
	return bind.Query("session.list"), nil
}

func (id MessageHashes) Select(bind *sqlite.Bind, op sqlite.Op) (string, error) {
	if op != sqlite.List {
		return "", sqlite.ErrNotImplemented.Withf("message hashes: %v", op)
	}
	bind.Set("session", uuid.UUID(id).String())
	return bind.Query("message.hashes"), nil
}

///////////////////////////////////////////////////////////////////////////////
// WRITERS

// Insert binds the session, and returns the query which creates it, with
// its identifier, serial, and times, as they are
func (s SessionInsert) Insert(bind *sqlite.Bind) (string, error) {
	if s.ID == uuid.Nil() {
		return "", llm.ErrBadParameter.With("a session needs its identifier")
	}
	meta, err := json.Marshal(s.SessionMeta)
	if err != nil {
		return "", err
	}
	usage, err := json.Marshal(s.Usage)
	if err != nil {
		return "", err
	}
	bind.Set("id", s.ID.String())
	bind.Set("serial", s.Serial)
	bind.Set("created", nanos(s.Created))
	bind.Set("modified", nanos(s.Modified))
	bind.Set("meta", string(meta))
	bind.Set("forgotten", s.Forgotten)
	bind.Set("usage", string(usage))
	return bind.Query("session.create"), nil
}

func (SessionInsert) Update(*sqlite.Bind) error {
	return sqlite.ErrNotImplemented.With("a session is changed with SessionUpdate")
}

func (SessionUpdate) Insert(*sqlite.Bind) (string, error) {
	return "", sqlite.ErrNotImplemented.With("a session is created with SessionInsert")
}

// Update binds what's changed of the session: its settings, how many times
// its messages were forgotten, its usage, and when it's modified
func (u SessionUpdate) Update(bind *sqlite.Bind) error {
	meta, err := json.Marshal(u.SessionMeta)
	if err != nil {
		return err
	}
	usage, err := json.Marshal(u.Usage)
	if err != nil {
		return err
	}
	bind.Set("modified", nanos(u.Modified))
	bind.Set("meta", string(meta))
	bind.Set("forgotten", u.Forgotten)
	bind.Set("usage", string(usage))
	return nil
}

///////////////////////////////////////////////////////////////////////////////
// READERS

func (list *SessionList) Scan(row sqlite.Row) error {
	var s schema.Session
	if err := scanSession(row, &s); err != nil {
		return err
	}
	list.Body = append(list.Body, s)
	return nil
}

func (list *SessionList) ScanCount(row sqlite.Row) error {
	return row.Scan(&list.Count)
}

// Scan reads a row of the session, the first of which sets it, and each
// with one of its messages, when it has any
func (s *Session) Scan(row sqlite.Row) error {
	var message *string
	if !s.Found {
		if err := scanSession(row, &s.Session, &message); err != nil {
			return err
		}
		s.Found = true
	} else if err := row.Scan(new(any), new(any), new(any), new(any), new(any), new(any), new(any), &message); err != nil {
		return err
	}
	if message == nil {
		return nil
	}
	var m providerschema.Message
	if err := json.Unmarshal([]byte(*message), &m); err != nil {
		return llm.ErrInternalServerError.Withf("session %q: message %d: %v", s.ID, len(s.Messages), err)
	}
	s.Messages = append(s.Messages, m)
	return nil
}

func (h *Hashes) Scan(row sqlite.Row) error {
	var seq int
	var hash []byte
	if err := row.Scan(&seq, &hash); err != nil {
		return err
	} else if seq != len(*h) {
		return llm.ErrInternalServerError.Withf("message %d is out of order, at %d", seq, len(*h))
	}
	*h = append(*h, hash)
	return nil
}

///////////////////////////////////////////////////////////////////////////////
// PRIVATE FUNCTIONS

// scanSession scans a row of a session, without its messages, and the rest
// of the row, into the values
func scanSession(row sqlite.Row, s *schema.Session, rest ...any) error {
	var id, meta, usage string
	var created, modified int64
	if err := row.Scan(append([]any{&id, &s.Serial, &created, &modified, &meta, &s.Forgotten, &usage}, rest...)...); err != nil {
		return err
	}
	parsed, err := uuid.Parse(id)
	if err != nil {
		return llm.ErrInternalServerError.Withf("session %q: %v", id, err)
	}
	s.ID = parsed
	s.Created = timeOf(created)
	s.Modified = timeOf(modified)
	s.SessionMeta = schema.SessionMeta{}
	if err := json.Unmarshal([]byte(meta), &s.SessionMeta); err != nil {
		return llm.ErrInternalServerError.Withf("session %q: %v", id, err)
	}
	s.Usage = schema.SessionUsage{}
	if err := json.Unmarshal([]byte(usage), &s.Usage); err != nil {
		return llm.ErrInternalServerError.Withf("session %q: %v", id, err)
	}
	return nil
}

// nanos returns the time as nanoseconds since 1970, as it's stored, or zero,
// when it's the zero time, which can't be
func nanos(t time.Time) int64 {
	if t.IsZero() {
		return 0
	}
	return t.UnixNano()
}

// timeOf returns the time of the nanoseconds since 1970, as they're stored,
// or the zero time, of zero
func timeOf(nanos int64) time.Time {
	if nanos == 0 {
		return time.Time{}
	}
	return time.Unix(0, nanos).UTC()
}
