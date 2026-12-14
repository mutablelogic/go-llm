// Package file is a store of the registry's sessions in a directory, of a
// file of each session, with its messages, as JSON. It's kept so sessions
// are moved from it to the SQLite store.
//
// Deprecated: use package sqlite, whose sessions are listed, and whose
// messages are paged, without reading every message.
package file

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
	"uuid"

	// Packages
	llm "github.com/mutablelogic/go-llm"
	schema "github.com/mutablelogic/go-llm/registry/schema"
	session "github.com/mutablelogic/go-llm/session"
	eventschema "github.com/mutablelogic/go-server/broadcaster/schema"
)

///////////////////////////////////////////////////////////////////////////////
// TYPES

// Store is a store of the registry's sessions in a directory, as a
// file of each session, with its messages, as JSON, named by its identifier,
// such as session-3b241101-e2bb-4255-8caf-4136c566a962.json, so they're kept
// when the server restarts, and a change to a session writes only its file.
// A file is written to a temporary file, which is renamed to it, so it's
// never written partly. It's safe to use concurrently.
type Store struct {
	mu  sync.Mutex
	dir string
}

var _ session.Store = (*Store)(nil)

///////////////////////////////////////////////////////////////////////////////
// GLOBALS

const (
	// sessionPrefix and sessionSuffix are of the name of a session's file
	sessionPrefix = "session-"
	sessionSuffix = ".json"
)

///////////////////////////////////////////////////////////////////////////////
// LIFECYCLE

// New returns a store of the registry's sessions in the directory, which is
// created, when it doesn't exist
func New(dir string) (*Store, error) {
	if strings.TrimSpace(dir) == "" {
		return nil, llm.ErrBadParameter.With("missing directory")
	} else if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	return &Store{dir: dir}, nil
}

///////////////////////////////////////////////////////////////////////////////
// PUBLIC METHODS

// Create writes a session with the settings, and no messages, with the
// identifier, or a new one, which is a random UUID, when it's the nil UUID,
// and a serial of one, and returns it. Returns ErrConflict when there's a
// session with the identifier.
func (s *Store) Create(_ context.Context, id uuid.UUID, meta schema.SessionMeta) (schema.Session, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if id == uuid.Nil() {
		id = uuid.New()
	}
	now := time.Now().UTC()
	session := schema.Session{ID: id, Serial: 1, Created: now, Modified: now, SessionMeta: meta}
	if _, err := os.Stat(s.Path(session.ID)); err == nil {
		return schema.Session{}, llm.ErrConflict.Withf("session %q exists", session.ID)
	}
	if err := s.write(session); err != nil {
		return schema.Session{}, err
	}
	return s.read(session.ID)
}

// Get returns the session with the identifier, with its messages. Returns
// ErrNotFound when there's none.
func (s *Store) Get(_ context.Context, id uuid.UUID) (schema.Session, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.read(id)
}

// Exists returns nil when the session with the identifier exists, or
// ErrNotFound when there's none, without reading its file, which, as it's
// replaced by a rename, needs no lock, so it's cheap however long the
// session is, and isn't held up by what's read or written
func (s *Store) Exists(_ context.Context, id uuid.UUID) error {
	info, err := os.Stat(s.Path(id))
	if errors.Is(err, fs.ErrNotExist) || (err == nil && !info.Mode().IsRegular()) {
		return llm.ErrNotFound.Withf("session %q", id)
	}
	return err
}

// ListMessages returns the session's messages which the request selects,
// as session.Messages does, of its file, which is read in full. Returns
// ErrNotFound when there's no session.
func (s *Store) ListMessages(_ context.Context, id uuid.UUID, req schema.MessageListRequest) (schema.MessageList, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	existing, err := s.read(id)
	if err != nil {
		return schema.MessageList{}, err
	}
	return session.Messages(existing.Messages, req), nil
}

// IDs returns the identifiers of the sessions, of the names of their files,
// without reading them, so a file which can't be read as a session, which
// List skips, is one of them
func (s *Store) IDs() ([]uuid.UUID, error) {
	entries, err := os.ReadDir(s.dir)
	if err != nil {
		return nil, err
	}
	var ids []uuid.UUID
	for _, entry := range entries {
		if id, ok := sessionID(entry.Name()); ok && !entry.IsDir() {
			ids = append(ids, id)
		}
	}
	return ids, nil
}

// List returns the sessions, without their messages, most recently modified
// first, from the request's offset, and at most its limit of them, and how
// many there are. A file which can't be read as a session is skipped.
func (s *Store) List(_ context.Context, req schema.SessionListRequest) (schema.SessionList, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	entries, err := os.ReadDir(s.dir)
	if err != nil {
		return schema.SessionList{}, err
	}
	var list []schema.Session
	for _, entry := range entries {
		id, ok := sessionID(entry.Name())
		if !ok || entry.IsDir() {
			continue
		}
		session, err := s.read(id)
		if err != nil {
			continue
		}
		session.Messages = nil
		list = append(list, session)
	}
	slices.SortFunc(list, func(a, b schema.Session) int {
		if c := b.Modified.Compare(a.Modified); c != 0 {
			return c
		}
		return a.ID.Compare(b.ID)
	})
	count := uint(len(list))
	list = list[min(req.Offset, count):]
	if req.Limit != nil {
		list = list[:min(*req.Limit, uint(len(list)))]
	}
	return schema.SessionList{SessionListRequest: req, Count: count, Body: list}, nil
}

// Put replaces the session with its identifier, when its serial is that
// session's, and returns it, with its serial one more, and when it was
// modified, keeping when it was created. Returns ErrNotFound when there's
// none, and ErrConflict when its serial isn't the session's.
func (s *Store) Put(_ context.Context, session schema.Session) (schema.Session, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	existing, err := s.read(session.ID)
	if err != nil {
		return schema.Session{}, err
	} else if existing.Serial != session.Serial {
		return schema.Session{}, llm.ErrConflict.Withf("session %q is at serial %d, not %d", session.ID, existing.Serial, session.Serial)
	}
	session.Serial++
	session.Created = existing.Created
	session.Modified = time.Now().UTC()
	if err := s.write(session); err != nil {
		return schema.Session{}, err
	}
	return s.read(session.ID)
}

// Delete deletes the session with the identifier, when the serial is its
// serial, or does nothing when there's none. Returns ErrConflict when the
// serial isn't its serial.
func (s *Store) Delete(_ context.Context, id uuid.UUID, serial uint64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	existing, err := s.read(id)
	if errors.Is(err, llm.ErrNotFound) {
		return nil
	} else if err != nil {
		return err
	} else if existing.Serial != serial {
		return llm.ErrConflict.Withf("session %q is at serial %d, not %d", id, existing.Serial, serial)
	}
	return os.Remove(s.Path(id))
}

// Watch sends no events, as only the server changes the sessions, until the
// context is cancelled, when the returned channel is sent nil
func (s *Store) Watch(ctx context.Context, ch chan<- eventschema.Change) (<-chan error, error) {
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

// Path returns the path of the file of the session with the identifier,
// which may not exist
func (s *Store) Path(id uuid.UUID) string {
	return filepath.Join(s.dir, sessionPrefix+id.String()+sessionSuffix)
}

// read returns the session with the identifier, from its file, which is the
// caller's to change, or ErrNotFound when there's none. The caller holds the
// lock.
func (s *Store) read(id uuid.UUID) (schema.Session, error) {
	data, err := os.ReadFile(s.Path(id))
	if errors.Is(err, fs.ErrNotExist) {
		return schema.Session{}, llm.ErrNotFound.Withf("session %q", id)
	} else if err != nil {
		return schema.Session{}, err
	}
	var session schema.Session
	if err := json.Unmarshal(data, &session); err != nil {
		return schema.Session{}, llm.ErrInternalServerError.Withf("session %q: %v", id, err)
	}
	return session, nil
}

// write writes the session to its file, by writing a temporary file, which
// only the user can read, and renaming it to the session's, so the file is
// never written partly. The caller holds the lock.
func (s *Store) write(session schema.Session) error {
	data, err := json.MarshalIndent(session, "", "  ")
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(s.dir, "."+sessionPrefix+"*.tmp")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if _, err := f.Write(data); err != nil {
		f.Close()
		return err
	} else if err := f.Chmod(0o600); err != nil {
		f.Close()
		return err
	} else if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(f.Name(), s.Path(session.ID))
}

///////////////////////////////////////////////////////////////////////////////
// PRIVATE FUNCTIONS

// sessionID returns the identifier of the session whose file has the name,
// and whether it is a session's file
func sessionID(name string) (uuid.UUID, bool) {
	value, ok := strings.CutPrefix(name, sessionPrefix)
	if !ok {
		return uuid.Nil(), false
	} else if value, ok = strings.CutSuffix(value, sessionSuffix); !ok {
		return uuid.Nil(), false
	}
	id, err := uuid.Parse(value)
	return id, err == nil
}
