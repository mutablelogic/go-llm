package sqlite_test

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"uuid"

	// Packages
	llm "github.com/mutablelogic/go-llm"
	schema "github.com/mutablelogic/go-llm/registry/schema"
	session "github.com/mutablelogic/go-llm/session"
	store "github.com/mutablelogic/go-llm/session/sqlite"
	test "github.com/mutablelogic/go-llm/session/test"
	sqlite "github.com/mutablelogic/go-sqlite"
	assert "github.com/stretchr/testify/assert"
	require "github.com/stretchr/testify/require"
)

func Test_Store(t *testing.T) {
	t.Run("Memory", func(t *testing.T) {
		test.Store(t, func(t *testing.T) session.Store {
			return newStore(t, sqlite.Memory)
		})
	})
	t.Run("File", func(t *testing.T) {
		test.Store(t, func(t *testing.T) session.Store {
			return newStore(t, filepath.Join(t.TempDir(), "llm.db"))
		})
	})
}

func Test_Database(t *testing.T) {
	ctx := context.Background()

	t.Run("Kept", func(t *testing.T) {
		// A session, with its messages, is kept when the database is opened
		// again, as when the server restarts
		path := filepath.Join(t.TempDir(), "llm.db")
		s := newStore(t, path)
		created, err := s.Create(ctx, uuid.Nil(), test.Meta())
		require.NoError(t, err)
		created.Messages = test.Messages("Hi", "Hello")
		put, err := s.Put(ctx, created)
		require.NoError(t, err)
		require.NoError(t, s.Close())

		got, err := newStore(t, path).Get(ctx, created.ID)
		require.NoError(t, err)
		assert.Equal(t, put.Serial, got.Serial)
		assert.True(t, put.Modified.Equal(got.Modified))
		assert.Len(t, got.Messages, 2)
	})

	t.Run("Import", func(t *testing.T) {
		// A session is imported as it is, with its serial, times and
		// messages, once
		s := newStore(t, sqlite.Memory)
		created, err := s.Create(ctx, uuid.Nil(), test.Meta())
		require.NoError(t, err)
		require.NoError(t, s.Delete(ctx, created.ID, created.Serial))
		created.Serial = 7
		created.Messages = test.Messages("Hi", "Hello", "Bye")
		require.NoError(t, s.Import(ctx, created))
		got, err := s.Get(ctx, created.ID)
		require.NoError(t, err)
		assert.Equal(t, uint64(7), got.Serial)
		assert.True(t, created.Created.Equal(got.Created))
		assert.Len(t, got.Messages, 3)
		assert.ErrorIs(t, s.Import(ctx, created), llm.ErrConflict)

		// One without its times keeps them unset
		untimed := schema.Session{ID: uuid.New(), Serial: 1, SessionMeta: test.Meta()}
		require.NoError(t, s.Import(ctx, untimed))
		got, err = s.Get(ctx, untimed.ID)
		require.NoError(t, err)
		assert.True(t, got.Created.IsZero())
		assert.True(t, got.Modified.IsZero())
	})

	t.Run("OwnerOnly", func(t *testing.T) {
		// The database, and its journals, are only the user's, when it's
		// created, and when one which others could read is opened
		if runtime.GOOS == "windows" {
			t.Skip("permissions are Unix's")
		}
		dir := t.TempDir()
		created := filepath.Join(dir, "created.db")
		s := newStore(t, created)
		_, err := s.Create(ctx, uuid.Nil(), test.Meta())
		require.NoError(t, err)
		assertOwnerOnly(t, created, created+"-wal", created+"-shm")

		opened := filepath.Join(dir, "opened.db")
		require.NoError(t, s.Close())
		require.NoError(t, os.Rename(created, opened))
		require.NoError(t, os.Chmod(opened, 0o644))
		for _, journal := range []string{"-wal", "-shm"} {
			if err := os.Rename(created+journal, opened+journal); err == nil {
				require.NoError(t, os.Chmod(opened+journal, 0o644))
			}
		}
		_, err = newStore(t, opened).Create(ctx, uuid.Nil(), test.Meta())
		require.NoError(t, err)
		assertOwnerOnly(t, opened, opened+"-wal", opened+"-shm")
	})

	t.Run("NoPath", func(t *testing.T) {
		_, err := store.New(ctx, " ")
		assert.ErrorIs(t, err, llm.ErrBadParameter)
	})
}

// assertOwnerOnly asserts the files which exist are only the user's
func assertOwnerOnly(t *testing.T, paths ...string) {
	t.Helper()
	for _, path := range paths {
		info, err := os.Stat(path)
		if os.IsNotExist(err) {
			continue
		}
		require.NoError(t, err)
		assert.Equal(t, os.FileMode(0o600), info.Mode().Perm(), path)
	}
}

// newStore returns a store of the database, which is closed with the test
func newStore(t *testing.T, path string) *store.Store {
	t.Helper()
	s, err := store.New(context.Background(), path)
	require.NoError(t, err)
	t.Cleanup(func() { _ = s.Close() })
	return s
}
