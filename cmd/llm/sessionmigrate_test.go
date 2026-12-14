//go:build !client

package main

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"uuid"

	// Packages
	schema "github.com/mutablelogic/go-llm/registry/schema"
	file "github.com/mutablelogic/go-llm/session/file"
	sqlite "github.com/mutablelogic/go-llm/session/sqlite"
	test "github.com/mutablelogic/go-llm/session/test"
	assert "github.com/stretchr/testify/assert"
	require "github.com/stretchr/testify/require"
)

func Test_MigrateSessions(t *testing.T) {
	// The sessions of the defaults, and of the files, are moved to the
	// database, apart from one it has, the defaults are cleared, and the
	// files renamed, so they aren't moved again
	ctx := context.Background()
	dir := t.TempDir()
	store, err := sqlite.New(ctx, filepath.Join(dir, sessionsFile))
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })
	kept, err := store.Create(ctx, uuid.Nil(), test.Meta())
	require.NoError(t, err)

	// A session of the defaults, and one which the database has already
	fromDefaults := schema.Session{ID: uuid.New(), Serial: 3, SessionMeta: test.Meta(), Messages: test.Messages("Hi")}
	stale := kept
	stale.Serial = 9
	d := &memDefaults{}
	require.NoError(t, d.Set(sessionsKey, []schema.Session{fromDefaults, stale}))
	d.Reload(t)

	// A session of a file, with its messages
	files, err := file.New(dir)
	require.NoError(t, err)
	fromFile, err := files.Create(ctx, uuid.Nil(), test.Meta())
	require.NoError(t, err)
	fromFile.Messages = test.Messages("Hi", "Hello", "Bye")
	fromFile, err = files.Put(ctx, fromFile)
	require.NoError(t, err)

	require.NoError(t, migrateSessions(ctx, nil, d, dir, store))
	assert.Nil(t, d.Get(sessionsKey))
	got, err := store.Get(ctx, fromDefaults.ID)
	require.NoError(t, err)
	assert.Equal(t, uint64(3), got.Serial)
	assert.Len(t, got.Messages, 1)
	got, err = store.Get(ctx, kept.ID)
	require.NoError(t, err)
	assert.Equal(t, uint64(1), got.Serial, "a session the database has is kept")
	got, err = store.Get(ctx, fromFile.ID)
	require.NoError(t, err)
	assert.Equal(t, fromFile.Serial, got.Serial)
	assert.True(t, fromFile.Modified.Equal(got.Modified))
	assert.Len(t, got.Messages, 3)

	_, err = os.Stat(files.Path(fromFile.ID))
	assert.True(t, os.IsNotExist(err))
	_, err = os.Stat(files.Path(fromFile.ID) + migratedSuffix)
	assert.NoError(t, err, "the file is kept, renamed")

	// Again, there's nothing to move
	require.NoError(t, migrateSessions(ctx, nil, d, dir, store))
	list, err := store.List(ctx, schema.SessionListRequest{})
	require.NoError(t, err)
	assert.Equal(t, uint(3), list.Count)
}
