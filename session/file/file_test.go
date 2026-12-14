package file_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"uuid"

	// Packages
	llm "github.com/mutablelogic/go-llm"
	schema "github.com/mutablelogic/go-llm/registry/schema"
	session "github.com/mutablelogic/go-llm/session"
	file "github.com/mutablelogic/go-llm/session/file"
	test "github.com/mutablelogic/go-llm/session/test"
	assert "github.com/stretchr/testify/assert"
	require "github.com/stretchr/testify/require"
)

func Test_Store(t *testing.T) {
	test.Store(t, func(t *testing.T) session.Store {
		return newStore(t, t.TempDir())
	})
}

func Test_Files(t *testing.T) {
	ctx := context.Background()

	t.Run("Kept", func(t *testing.T) {
		// A session is kept in a file of its own, which only the user can
		// read, when the store is made again, as when the server restarts,
		// and no temporary files are left
		dir := filepath.Join(t.TempDir(), "llm")
		store := newStore(t, dir)
		created, err := store.Create(ctx, uuid.Nil(), test.Meta())
		require.NoError(t, err)
		created.Messages = test.Messages("Hi", "Hello")
		put, err := store.Put(ctx, created)
		require.NoError(t, err)

		info, err := os.Stat(store.Path(created.ID))
		require.NoError(t, err)
		assert.Equal(t, os.FileMode(0o600), info.Mode().Perm())
		assert.Equal(t, filepath.Join(dir, "session-"+created.ID.String()+".json"), store.Path(created.ID))
		entries, err := os.ReadDir(dir)
		require.NoError(t, err)
		assert.Len(t, entries, 1, "no temporary files are left")

		got, err := newStore(t, dir).Get(ctx, created.ID)
		require.NoError(t, err)
		assert.Equal(t, put.Serial, got.Serial)
		assert.Len(t, got.Messages, 2)
	})

	t.Run("Skipped", func(t *testing.T) {
		// Files which aren't sessions aren't listed
		dir := t.TempDir()
		store := newStore(t, dir)
		_, err := store.Create(ctx, uuid.Nil(), test.Meta())
		require.NoError(t, err)
		require.NoError(t, os.WriteFile(filepath.Join(dir, "defaults.json"), []byte(`{}`), 0o600))
		require.NoError(t, os.WriteFile(filepath.Join(dir, "session-not-a-uuid.json"), []byte(`{}`), 0o600))
		list, err := store.List(ctx, schema.SessionListRequest{})
		require.NoError(t, err)
		assert.Equal(t, uint(1), list.Count)

		// IDs has every session's file, which can be read or not
		ids, err := store.IDs()
		require.NoError(t, err)
		assert.Len(t, ids, 1)
		broken := uuid.New()
		require.NoError(t, os.WriteFile(store.Path(broken), []byte(`{`), 0o600))
		ids, err = store.IDs()
		require.NoError(t, err)
		assert.Contains(t, ids, broken)
		assert.Len(t, ids, 2)
	})

	t.Run("NoDirectory", func(t *testing.T) {
		_, err := file.New(" ")
		assert.ErrorIs(t, err, llm.ErrBadParameter)
	})
}

// newStore returns a store of the sessions in the directory
func newStore(t *testing.T, dir string) *file.Store {
	t.Helper()
	store, err := file.New(dir)
	require.NoError(t, err)
	return store
}
