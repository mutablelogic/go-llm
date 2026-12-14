package messaging

import (
	"context"
	"uuid"

	// Packages
	llm "github.com/mutablelogic/go-llm"
	schema "github.com/mutablelogic/go-llm/messaging/schema"
	broadcaster "github.com/mutablelogic/go-server/broadcaster"
	trace "go.opentelemetry.io/otel/trace"
)

///////////////////////////////////////////////////////////////////////////////
// TYPES

// Opt is an option of messaging
type Opt func(*opt) error

type opt struct {
	providers   []Provider
	broadcaster *broadcaster.Broadcaster
	tracer      trace.Tracer
	chat        ChatFunc
	session     SessionFunc
	open        OpenFunc
	links       LinkFunc
	position    PositionFunc
	place       PlaceFunc
}

// PlaceFunc returns the name of the area at the coordinates, such as the
// district, and city, which a place a message is sent with is in
type PlaceFunc func(ctx context.Context, lat, lon float64) (string, error)

// PositionFunc sets where the person is, from the position they shared, in
// the channel's chat, for the channel's session, such as by setting their
// location, from the channel's provider
type PositionFunc func(ctx context.Context, channel schema.Channel, position Position) error

// ChatFunc sends the message, which was sent in the channel's chat, to the
// channel's session, and returns once its model has replied, such as by
// chatting in it. The reply is sent to the session's channels by Reply,
// which the session calls with it. It calls the progress function with
// each line which says what's happening, as it replies, such as what the
// tools it calls are doing, which is shown in the chat.
type ChatFunc func(ctx context.Context, channel schema.Channel, message Message, progress func(line string)) error

// SessionFunc returns nil when the session with the identifier exists, or
// ErrNotFound when it doesn't
type SessionFunc func(context.Context, uuid.UUID) error

///////////////////////////////////////////////////////////////////////////////
// LIFECYCLE

func (o *opt) apply(opts []Opt) error {
	for _, fn := range opts {
		if err := fn(o); err != nil {
			return err
		}
	}
	return nil
}

///////////////////////////////////////////////////////////////////////////////
// OPTIONS

// WithProvider adds the messaging provider, such as Telegram, whose chats
// can be connected. Returns ErrBadParameter when it's nil, and ErrConflict
// when one with its name was added.
func WithProvider(provider Provider) Opt {
	return func(o *opt) error {
		if provider == nil {
			return llm.ErrBadParameter.With("missing messaging provider")
		}
		for _, other := range o.providers {
			if other.Name() == provider.Name() {
				return llm.ErrConflict.Withf("messaging provider %q added twice", provider.Name())
			}
		}
		o.providers = append(o.providers, provider)
		return nil
	}
}

// WithBroadcaster sets the broadcaster which Run watches for the sessions
// which are deleted, whose channels are disconnected
func WithBroadcaster(b *broadcaster.Broadcaster) Opt {
	return func(o *opt) error {
		if b == nil {
			return llm.ErrBadParameter.With("missing broadcaster")
		}
		o.broadcaster = b
		return nil
	}
}

// WithTracer sets the tracer which traces what's sent, and received, or
// none, when it's nil
func WithTracer(tracer trace.Tracer) Opt {
	return func(o *opt) error {
		o.tracer = tracer
		return nil
	}
}

// WithChat sets the function which sends a message from a channel to its
// session, without which the messages are ignored
func WithChat(fn ChatFunc) Opt {
	return func(o *opt) error {
		o.chat = fn
		return nil
	}
}

// WithSessions sets the function which says whether a session exists, so a
// chat isn't connected to a session which was deleted, and a channel whose
// session was deleted, such as when the event that it was deleted was
// missed, is disconnected, when a message from it can't be answered
func WithSessions(fn SessionFunc) Opt {
	return func(o *opt) error {
		o.session = fn
		return nil
	}
}

// LinkFunc returns the text which is sent to a chat, with its links which a
// chat can't open, such as to a workspace's files, as links it can, such as
// to the server's https endpoint, or their text, without one
type LinkFunc func(text string) string

// WithLinks sets the function which changes the links of the text which is
// sent to a chat, such as a reply's, or the send tool's, so they open
func WithLinks(fn LinkFunc) Opt {
	return func(o *opt) error {
		o.links = fn
		return nil
	}
}

// WithFiles sets the function which opens a session's files, so they're
// sent to its channels, with its replies, by the providers which can send
// files, without which only text is sent
func WithFiles(fn OpenFunc) Opt {
	return func(o *opt) error {
		o.open = fn
		return nil
	}
}

// WithPosition sets the function which sets where the person is, from a
// position shared in a chat with them alone, such as a location. Without
// it, shared positions are ignored.
func WithPosition(fn PositionFunc) Opt {
	return func(o *opt) error {
		if fn == nil {
			return llm.ErrBadParameter.With("missing position")
		}
		o.position = fn
		return nil
	}
}

// WithPlaces sets the function which names the area the places a message is
// sent with are in, as their addresses. Without it, places have none.
func WithPlaces(fn PlaceFunc) Opt {
	return func(o *opt) error {
		if fn == nil {
			return llm.ErrBadParameter.With("missing places")
		}
		o.place = fn
		return nil
	}
}
