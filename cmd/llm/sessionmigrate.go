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

// migrateSessions moves the sessions of the files of the directory, and
// then those which the defaults have, to the store, which keeps a session it
// has already. A file which can't be read is an error. The sessions are removed from the defaults, and each file is
// renamed, with migratedSuffix, once it's moved.
func migrateSessions(ctx context.Context, logger *slog.Logger, d defaults, dir string, sessions session.Store) error {
	if logger == nil {
		logger = slog.New(slog.DiscardHandler)
	}
	store, ok := sessions.(importer)
	if !ok {
		return llm.ErrNotImplemented.With("sessions can't be moved to the store")
	}

	// The sessions of the files, first, as a session which the defaults
	// have too was moved to its file, which is newer. Each file is read, or
	// the server doesn't start, so a session which can't be isn't missing
	// from the store, as its resources would be cleaned.
	files, err := file.New(dir)
	if err != nil {
		return err
	}
	ids, err := files.IDs()
	if err != nil {
		return err
	}
	for _, id := range ids {
		session, err := files.Get(ctx, id)
		if err != nil {
			return llm.ErrInternalServerError.Withf("session %q isn't moved to the database, so move %q from the folder, or fix it: %v", id, files.Path(id), err)
		} else if err := store.Import(ctx, session); err != nil && !errors.Is(err, llm.ErrConflict) {
			return err
		} else if err := os.Rename(files.Path(id), files.Path(id)+migratedSuffix); err != nil {
			return err
		}
	}
	if len(ids) > 0 {
		logger.InfoContext(ctx, "sessions moved from files to the database", "sessions", len(ids))
	}

	// The sessions of the defaults, which the store keeps, when it has
	// them, such as from their files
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
	return nil
}
