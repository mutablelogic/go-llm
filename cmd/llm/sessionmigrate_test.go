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

	// A session of a file, with its messages, whose older copy the
	// defaults have too, which isn't moved
	files, err := file.New(dir)
	require.NoError(t, err)
	fromFile, err := files.Create(ctx, uuid.Nil(), test.Meta())
	require.NoError(t, err)
	older := fromFile
	older.Messages = test.Messages("Hi")
	fromFile.Messages = test.Messages("Hi", "Hello", "Bye")
	fromFile, err = files.Put(ctx, fromFile)
	require.NoError(t, err)
	require.NoError(t, d.Set(sessionsKey, []schema.Session{fromDefaults, stale, older}))
	d.Reload(t)

	require.NoError(t, migrateSessions(ctx, nil, d, dir, store))
	assert.Nil(t, d.Get(sessionsKey))
	got, err := store.Get(ctx, fromDefaults.ID)
	require.NoError(t, err)
	assert.Equal(t, uint64(3), got.Serial)
	assert.Len(t, got.Messages, 1)
	assert.True(t, got.Created.IsZero(), "a time which isn't set isn't made up")
	assert.True(t, got.Modified.IsZero())
	got, err = store.Get(ctx, kept.ID)
	require.NoError(t, err)
	assert.Equal(t, uint64(1), got.Serial, "a session the database has is kept")
	got, err = store.Get(ctx, fromFile.ID)
	require.NoError(t, err)
	assert.Equal(t, fromFile.Serial, got.Serial)
	assert.True(t, fromFile.Modified.Equal(got.Modified))
	assert.Len(t, got.Messages, 3, "a file's session is newer than the defaults'")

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

func Test_MigrateSessionsUnreadable(t *testing.T) {
	// A file which can't be read as a session stops the server, and is left
	// as it is, so its session isn't missing from the database, and the
	// sessions of the defaults aren't moved yet
	ctx := context.Background()
	dir := t.TempDir()
	store, err := sqlite.New(ctx, filepath.Join(dir, sessionsFile))
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })
	files, err := file.New(dir)
	require.NoError(t, err)
	broken := uuid.New()
	require.NoError(t, os.WriteFile(files.Path(broken), []byte(`{"id":`), 0o600))
	d := &memDefaults{}
	require.NoError(t, d.Set(sessionsKey, []schema.Session{{ID: uuid.New(), Serial: 1, SessionMeta: test.Meta()}}))
	d.Reload(t)

	err = migrateSessions(ctx, nil, d, dir, store)
	require.Error(t, err)
	assert.Contains(t, err.Error(), files.Path(broken))
	_, err = os.Stat(files.Path(broken))
	assert.NoError(t, err, "the file is left")
	assert.NotNil(t, d.Get(sessionsKey))
}
