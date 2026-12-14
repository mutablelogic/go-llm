//go:build !client

// Package cmd has the sessions' flags for the server, and opens their store
package cmd

import (
	"context"
	"errors"
	"time"
	"uuid"

	// Packages
	registry "github.com/mutablelogic/go-llm/registry"
	session "github.com/mutablelogic/go-llm/session"
	file "github.com/mutablelogic/go-llm/session/file"
	sqlite "github.com/mutablelogic/go-llm/session/sqlite"
	server "github.com/mutablelogic/go-server"
)

///////////////////////////////////////////////////////////////////////////////
// TYPES

// Flags are the sessions' flags for the server: how long a session is kept
// after it last changed, such as when the person last chatted in it, which
// is in days, such as 14d, or hours, or zero, to keep sessions until they're
// deleted
type Flags struct {
	Retention time.Duration `name:"retention" help:"How long a session is kept after it last changed, such as when it was last chatted in, unless it has a heartbeat, which fires again, or fired lately, such as 14d, or 0 to keep sessions until they're deleted." default:"14d" env:"LLM_SESSION_RETENTION"`
}

///////////////////////////////////////////////////////////////////////////////
// PUBLIC METHODS

// Opt returns the option which deletes the sessions which haven't changed
// for longer than they're kept, unless the function keeps one, such as one
// with a heartbeat
func (flags Flags) Opt(keep func(context.Context, uuid.UUID) (bool, error)) registry.Opt {
	return registry.WithSessionRetention(flags.Retention, keep)
}

// WithFileStore opens the store of the sessions in the directory, as a file
// of each session, which is created when it doesn't exist, and then calls
// the function with it, returning any error. It will be deprecated, with
// the file store, once sessions are moved to SQLite: use WithSqliteStore.
func (flags Flags) WithFileStore(ctx server.Cmd, dir string, fn func(session.Store) error) error {
	store, err := file.New(dir)
	if err != nil {
		return err
	}
	ctx.Logger().InfoContext(ctx.Context(), "session store", "dir", dir)
	return fn(store)
}

// WithSqliteStore opens the store of the sessions in the SQLite database of
// the path, which is created when it doesn't exist, or sqlite.Memory, with
// the server's tracer, and then the options, and then calls the function
// with it, closing it when the function returns, and returning any error
func (flags Flags) WithSqliteStore(ctx server.Cmd, path string, fn func(session.Store) error, opts ...sqlite.Opt) (err error) {
	opts = append([]sqlite.Opt{sqlite.WithTracer(ctx.Tracer())}, opts...)
	store, err := sqlite.New(ctx.Context(), path, opts...)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, store.Close()) }()
	ctx.Logger().InfoContext(ctx.Context(), "session store", "path", path)
	return fn(store)
}
