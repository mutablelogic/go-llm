package test

import (
	"context"
	"sync"

	// Packages
	llm "github.com/mutablelogic/go-llm"
	schema "github.com/mutablelogic/go-llm/registry/schema"
	session "github.com/mutablelogic/go-llm/session"
	store "github.com/mutablelogic/go-llm/session/sqlite"
	eventschema "github.com/mutablelogic/go-server/broadcaster/schema"
	sqlite "github.com/mutablelogic/go-sqlite"
)

///////////////////////////////////////////////////////////////////////////////
// TYPES

// SessionStore is a store of sessions in a SQLite database in memory, whose
// identifiers are version 7 UUIDs, which are in the order the sessions are
// created, for tests. Its watchers are sent the events which Changed is
// called with, as changes which others made.
type SessionStore struct {
	*store.Store
	mu       sync.Mutex
	watchers map[chan<- eventschema.Change]struct{}
}

var _ session.Store = (*SessionStore)(nil)

///////////////////////////////////////////////////////////////////////////////
// LIFECYCLE

// NewSessionStore returns a store of sessions in memory, which has none
func NewSessionStore() *SessionStore {
	s, err := store.New(context.Background(), sqlite.Memory)
	if err != nil {
		panic(err)
	}
	return &SessionStore{Store: s, watchers: make(map[chan<- eventschema.Change]struct{})}
}

///////////////////////////////////////////////////////////////////////////////
// PUBLIC METHODS

// Watch sends the events which Changed is called with to the channel,
// until the context is cancelled, when the returned channel is sent nil
func (m *SessionStore) Watch(ctx context.Context, ch chan<- eventschema.Change) (<-chan error, error) {
	if ch == nil {
		return nil, llm.ErrBadParameter.With("missing channel")
	}
	m.mu.Lock()
	m.watchers[ch] = struct{}{}
	m.mu.Unlock()
	done := make(chan error, 1)
	go func() {
		<-ctx.Done()
		m.mu.Lock()
		delete(m.watchers, ch)
		m.mu.Unlock()
		done <- nil
	}()
	return done, nil
}

// Changed sends the event to the watchers, as a change which others made,
// such as another server, and returns how many it was sent to
func (m *SessionStore) Changed(event eventschema.Change) int {
	m.mu.Lock()
	defer m.mu.Unlock()
	for ch := range m.watchers {
		ch <- event
	}
	return len(m.watchers)
}

// Len returns how many sessions there are
func (m *SessionStore) Len() int {
	list, err := m.List(context.Background(), schema.SessionListRequest{})
	if err != nil {
		panic(err)
	}
	return int(list.Count)
}
