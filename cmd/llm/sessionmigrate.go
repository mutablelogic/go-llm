//go:build !client

package main

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"os"

	// Packages
	llm "github.com/mutablelogic/go-llm"
	schema "github.com/mutablelogic/go-llm/registry/schema"
	session "github.com/mutablelogic/go-llm/session"
	file "github.com/mutablelogic/go-llm/session/file"
)

// This file moves the sessions which were kept before the database: in the
// defaults, and then in a file of each session, to the database. It can be
// removed, with its test, once every server has started with the database.

///////////////////////////////////////////////////////////////////////////////
// GLOBALS

const (
	// sessionsKey is the key of the defaults which the sessions were kept in,
	// before they were kept in files
	sessionsKey = "llm.sessions"

	// migratedSuffix is added to the name of a session's file, once it's
	// moved to the database, so it's kept, but not moved again
	migratedSuffix = ".migrated"
)

///////////////////////////////////////////////////////////////////////////////
// TYPES

// importer is a store which creates a session as it is, such as the SQLite
// store, which sessions are moved to
type importer interface {
	Import(context.Context, schema.Session) error
}

///////////////////////////////////////////////////////////////////////////////
// PRIVATE FUNCTIONS

// migrateSessions moves the sessions which the defaults have, and the
// files of the directory, to the store, which keeps a session it has
// already. The sessions are removed from the defaults, and each file is
// renamed, with migratedSuffix, once it's moved.
func migrateSessions(ctx context.Context, logger *slog.Logger, d defaults, dir string, sessions session.Store) error {
	if logger == nil {
		logger = slog.New(slog.DiscardHandler)
	}
	store, ok := sessions.(importer)
	if !ok {
		return llm.ErrNotImplemented.With("sessions can't be moved to the store")
	}

	// The sessions of the defaults
	if value := d.Get(sessionsKey); value != nil {
		data, err := json.Marshal(value)
		if err != nil {
			return err
		}
		var list []schema.Session
		if err := json.Unmarshal(data, &list); err != nil {
			return llm.ErrInternalServerError.Withf("%s: %v", sessionsKey, err)
		}
		for _, session := range list {
			if err := store.Import(ctx, session); err != nil && !errors.Is(err, llm.ErrConflict) {
				return err
			}
		}
		if err := d.Set(sessionsKey, nil); err != nil {
			return err
		}
		logger.InfoContext(ctx, "sessions moved from the defaults to the database", "sessions", len(list))
	}

	// The sessions of the files
	files, err := file.New(dir)
	if err != nil {
		return err
	}
	list, err := files.List(ctx, schema.SessionListRequest{})
	if err != nil {
		return err
	}
	for _, listed := range list.Body {
		session, err := files.Get(ctx, listed.ID)
		if err != nil {
			return err
		} else if err := store.Import(ctx, session); err != nil && !errors.Is(err, llm.ErrConflict) {
			return err
		} else if err := os.Rename(files.Path(session.ID), files.Path(session.ID)+migratedSuffix); err != nil {
			return err
		}
	}
	if list.Count > 0 {
		logger.InfoContext(ctx, "sessions moved from files to the database", "sessions", list.Count)
	}
	return nil
}
