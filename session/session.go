// Package session is the store of the registry's sessions: its interface,
// and its implementations, which are in its packages, such as file, of a
// file of each session, and sqlite, of a database
package session

import (
	"context"
	"uuid"

	// Packages
	schema "github.com/mutablelogic/go-llm/registry/schema"
	eventschema "github.com/mutablelogic/go-server/broadcaster/schema"
)

///////////////////////////////////////////////////////////////////////////////
// TYPES

// Store has sessions, each with its identifier and serial, which the
// store sets, and changes each time the session is stored, so a change is
// made to the session as it was last seen, rather than a newer one, such as
// when two replies are added to it at once
type Store interface {
	// Create creates a session with the identifier, or a new one, when it's
	// the nil UUID, with the settings, and no messages, and returns it, with
	// its identifier, serial, and when it was created. Returns ErrConflict
	// when there's a session with the identifier.
	Create(ctx context.Context, id uuid.UUID, meta schema.SessionMeta) (schema.Session, error)

	// Get returns the session with the identifier, with its messages.
	// Returns ErrNotFound when there's none.
	Get(ctx context.Context, id uuid.UUID) (schema.Session, error)

	// Exists returns nil when the session with the identifier exists, or
	// ErrNotFound when there's none, without reading its messages, so it's
	// cheap however long the session is
	Exists(ctx context.Context, id uuid.UUID) error

	// List returns the sessions, without their messages, most recently
	// modified first, from the request's offset, and at most its limit of
	// them, and how many there are
	List(context.Context, schema.SessionListRequest) (schema.SessionList, error)

	// Put replaces the session with its identifier, when its serial is that
	// session's, and returns it, with its new serial, and when it was
	// modified. Returns ErrNotFound when there's none, and ErrConflict when
	// its serial isn't the session's, as it was changed since it was seen.
	Put(context.Context, schema.Session) (schema.Session, error)

	// Delete deletes the session with the identifier, when the serial is its
	// serial, or does nothing when there's none. Returns ErrConflict when the
	// serial isn't its serial, as it was changed since it was seen.
	Delete(ctx context.Context, id uuid.UUID, serial uint64) error

	// Watch sends the store's events to the channel, when its sessions are
	// changed by others, such as other servers, from when it returns, until
	// the context is cancelled, as the registry's Watch does: the table is
	// registry.SessionTable, the row the session's identifier, and when it was
	// created or updated, the data is its serial, as a SessionEvent. It
	// returns a channel which is sent nil, or an error when the store stops,
	// once the watch has ended. A store which isn't changed by others, such
	// as files which only its server writes, sends no events.
	Watch(context.Context, chan<- eventschema.Change) (<-chan error, error)
}
