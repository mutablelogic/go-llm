package memory

import (
	"context"

	// Packages
	llm "github.com/mutablelogic/go-llm"
	schema "github.com/mutablelogic/go-llm/memory/schema"
	broadcaster "github.com/mutablelogic/go-server/broadcaster"
	trace "go.opentelemetry.io/otel/trace"
)

///////////////////////////////////////////////////////////////////////////////
// TYPES

// Opt is an option of the memory
type Opt func(*opt) error

type opt struct {
	broadcaster *broadcaster.Broadcaster
	tracer      trace.Tracer
	lookup      Lookup
	moved       MovedFunc
}

// MovedFunc is told when a position, shared in a session, is in another
// place from the one which was known, with the details, as they are then,
// such as to run a task there
type MovedFunc func(context.Context, schema.Move, schema.Details)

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

// WithBroadcaster sets the broadcaster which the memory publishes its
// changes to: when a detail becomes known, or declined, which is created,
// changes, which is updated, or is forgotten, which is deleted. Their schema
// is Name, which is memory, their table is DetailTable, their rows are the
// details' fields, such as location, and their data is the detail, when
// there is one.
func WithBroadcaster(b *broadcaster.Broadcaster) Opt {
	return func(o *opt) error {
		if b == nil {
			return llm.ErrBadParameter.With("missing broadcaster")
		}
		o.broadcaster = b
		return nil
	}
}

// WithTracer sets the tracer which traces the memory's changes, and
// loading its details, or none, when it's nil
func WithTracer(tracer trace.Tracer) Opt {
	return func(o *opt) error {
		o.tracer = tracer
		return nil
	}
}

// WithLookup sets what names the place at a position, and finds its time
// zone, when the person's position is set, such as from their browser, or a
// location they shared in a chat. Without it, the location is the position's
// coordinates, and the time zone is only set when it's given.
func WithLookup(lookup Lookup) Opt {
	return func(o *opt) error {
		if lookup == nil {
			return llm.ErrBadParameter.With("missing lookup")
		}
		o.lookup = lookup
		return nil
	}
}

// WithMoved sets what's told when a position which is set, and shared in a
// session, is in another place from the location which was known. It's
// told after the location is set, and shouldn't keep the request waiting.
func WithMoved(fn MovedFunc) Opt {
	return func(o *opt) error {
		if fn == nil {
			return llm.ErrBadParameter.With("missing moved")
		}
		o.moved = fn
		return nil
	}
}
