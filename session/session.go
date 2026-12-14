// Package session is the store of the registry's sessions: its interface,
// and its implementations, which are in its packages, such as file, of a
// file of each session, and sqlite, of a database
package session

import (
	"context"
	"uuid"

	// Packages
	providerschema "github.com/mutablelogic/go-llm/provider/schema"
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

	// ListMessages returns the session's messages which the request
	// selects, as Messages does, without reading those it doesn't. Returns
	// ErrNotFound when there's no session.
	ListMessages(ctx context.Context, id uuid.UUID, req schema.MessageListRequest) (schema.MessageList, error)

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

///////////////////////////////////////////////////////////////////////////////
// PUBLIC FUNCTIONS

// Messages returns the messages which the request selects, which a store's
// ListMessages returns: of the role, when it has one, of the conversation's
// context only, when it's asked for, which is from its last marker whose
// summary was written, from the offset, or, when that's negative, that many
// from the end, and at most the limit of them, with how many there are, and
// the offset they start at, from the start
func Messages(messages []providerschema.Message, req schema.MessageListRequest) schema.MessageList {
	if req.Context {
		messages = messages[ContextStart(messages):]
	}
	body := make([]providerschema.Message, 0, len(messages))
	for _, message := range messages {
		if req.Role == "" || message.Role() == req.Role {
			body = append(body, message)
		}
	}
	count := len(body)
	offset := Offset(req.Offset, uint(count))
	body = body[offset:]
	if req.Limit != nil && *req.Limit < uint(len(body)) {
		// Compared unsigned, so a limit which is more than an int doesn't
		// overflow
		body = body[:*req.Limit]
	}
	list := schema.MessageList{MessageListRequest: req, Count: uint(count), Body: body}
	list.Offset = offset
	return list
}

// ContextStart returns the index of the first message of the conversation's
// context, which is its last marker whose summary was written, or zero, when
// it has none
func ContextStart(messages []providerschema.Message) int {
	for i := len(messages) - 1; i >= 0; i-- {
		if Summarized(messages[i]) {
			return i
		}
	}
	return 0
}

// Summarized returns whether the message is a marker whose summary was
// written, which the conversation's context starts at
func Summarized(message providerschema.Message) bool {
	return message.Marker != nil && message.Marker.Status == providerschema.MarkerSummarized
}

// Offset returns the offset of the count of messages, which, when it's
// negative, is that many from the end, from the start, and at most the count
func Offset(offset int, count uint) int {
	if offset < 0 {
		offset = max(int(count)+offset, 0)
	}
	return min(offset, int(count))
}
