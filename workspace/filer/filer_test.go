package filer_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	// Packages
	gofiler "github.com/mutablelogic/go-filer"
	filerfs "github.com/mutablelogic/go-filer/backend/fs"
	llm "github.com/mutablelogic/go-llm"
	client "github.com/mutablelogic/go-llm/mcp/client"
	workspace "github.com/mutablelogic/go-llm/workspace"
	filer "github.com/mutablelogic/go-llm/workspace/filer"
	schema "github.com/mutablelogic/go-llm/workspace/schema"
	eventschema "github.com/mutablelogic/go-server/broadcaster/schema"
	assert "github.com/stretchr/testify/assert"
	require "github.com/stretchr/testify/require"
)

// backend returns a go-filer backend of the directory
func backend(t *testing.T, dir string) gofiler.Filer {
	t.Helper()
	f, err := filerfs.New("code", dir, nil, gofiler.Opts{})
	require.NoError(t, err)
	t.Cleanup(func() { _ = f.Close() })
	return f
}

// uris returns the URIs of the folders, and files, listed
func uris(list *schema.ListResponse) []string {
	var result []string
	for _, r := range list.Body {
		result = append(result, r.URI)
	}
	return result
}

func Test_Workspace(t *testing.T) {
	// The root of the code tree, as a workspace
	ctx := t.Context()
	ws, err := filer.New("code", backend(t, "../.."))
	require.NoError(t, err)

	t.Run("Top", func(t *testing.T) {
		list, err := ws.List(ctx, schema.ListRequest{Limit: filer.MaxLimit})
		require.NoError(t, err)
		assert.Contains(t, uris(list), "file:///go.mod")
		assert.Contains(t, uris(list), "file:///workspace/")
		for _, r := range list.Body {
			if r.URI == "file:///workspace/" {
				assert.True(t, r.IsFolder())
				assert.Equal(t, "workspace", r.Name)
			}
			if r.URI == "file:///go.mod" {
				assert.Positive(t, r.Size)
				assert.False(t, r.Modified.IsZero())
			}
			assert.False(t, strings.HasPrefix(r.Name, "."), "hidden files are skipped: %s", r.Name)
		}
	})

	t.Run("Folder", func(t *testing.T) {
		list, err := ws.List(ctx, schema.ListRequest{Path: "workspace/filer"})
		require.NoError(t, err)
		assert.Contains(t, uris(list), "file:///workspace/filer/filer.go")
		assert.NotContains(t, uris(list), "file:///workspace/filer/", "the folder isn't in itself")
	})

	t.Run("File", func(t *testing.T) {
		// A file's path lists the file
		list, err := ws.List(ctx, schema.ListRequest{Path: "workspace/filer/filer.go"})
		require.NoError(t, err)
		assert.Equal(t, []string{"file:///workspace/filer/filer.go"}, uris(list))
		assert.False(t, list.Body[0].IsFolder())
		assert.Positive(t, list.Body[0].Size)
	})

	t.Run("Recursive", func(t *testing.T) {
		list, err := ws.List(ctx, schema.ListRequest{Path: "workspace", Recursive: true, Limit: filer.MaxLimit})
		require.NoError(t, err)
		assert.Contains(t, uris(list), "file:///workspace/schema/uri.go")
	})

	t.Run("Pages", func(t *testing.T) {
		// Pages, from a cursor, which don't overlap, and are in order
		var all []string
		req := schema.ListRequest{Path: "workspace", Recursive: true, Limit: 3}
		for range 100 {
			list, err := ws.List(ctx, req)
			require.NoError(t, err)
			assert.LessOrEqual(t, len(list.Body), 3)
			all = append(all, uris(list)...)
			if list.Next == "" {
				break
			}
			req.Cursor = list.Next
		}
		whole, err := ws.List(ctx, schema.ListRequest{Path: "workspace", Recursive: true, Limit: filer.MaxLimit})
		require.NoError(t, err)
		assert.Equal(t, uris(whole), all)
	})

	t.Run("Read", func(t *testing.T) {
		resource, err := ws.Read(ctx, "file:///go.mod")
		require.NoError(t, err)
		assert.Equal(t, "go.mod", resource.Name())
		data, err := llm.ReadAll(ctx, resource)
		require.NoError(t, err)
		assert.True(t, strings.HasPrefix(string(data), "module github.com/mutablelogic/go-llm"))
		n, ok := llm.ContentLength(resource)
		assert.True(t, ok)
		assert.Equal(t, int64(len(data)), n)

		_, err = ws.Read(ctx, "file:///workspace/")
		assert.ErrorIs(t, err, llm.ErrBadParameter, "a folder")
		_, err = ws.Read(ctx, "file:///missing.md")
		assert.ErrorIs(t, err, llm.ErrNotFound)
		_, err = ws.Read(ctx, "http://example.com/go.mod")
		assert.ErrorIs(t, err, llm.ErrBadParameter, "not a file's URI")
	})
}

func Test_Encoding(t *testing.T) {
	// URIs are percent-encoded, and read, encoded, or as they're typed
	ctx := t.Context()
	dir := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "a b"), 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "a b", "report #1%.md"), []byte("# R"), 0o600))
	ws, err := filer.New("code", backend(t, dir))
	require.NoError(t, err)

	list, err := ws.List(ctx, schema.ListRequest{Recursive: true})
	require.NoError(t, err)
	assert.Equal(t, []string{"file:///a%20b/", "file:///a%20b/report%20%231%25.md"}, uris(list))
	for _, uri := range []string{"file:///a%20b/report%20%231%25.md", "file:///a b/report #1%.md"} {
		resource, err := ws.Read(ctx, uri)
		require.NoError(t, err, uri)
		assert.Equal(t, "file:///a%20b/report%20%231%25.md", resource.URI())
		data, err := llm.ReadAll(ctx, resource)
		require.NoError(t, err)
		assert.Equal(t, "# R", string(data))
	}
}

func Test_ReadGone(t *testing.T) {
	// A file which is deleted after it's found, but before it's read, isn't
	// found
	ctx := t.Context()
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "a.md"), []byte("# A"), 0o600))
	ws, err := filer.New("code", backend(t, dir))
	require.NoError(t, err)
	resource, err := ws.Read(ctx, "file:///a.md")
	require.NoError(t, err)
	require.NoError(t, os.Remove(filepath.Join(dir, "a.md")))
	_, err = llm.ReadAll(ctx, resource)
	assert.ErrorIs(t, err, llm.ErrNotFound)
}

func Test_Watch(t *testing.T) {
	// A file which is created is said to be, once it's watching
	ctx := t.Context()
	dir := t.TempDir()
	ws, err := filer.New("code", backend(t, dir))
	require.NoError(t, err)
	changes := make(chan schema.Change, 16)
	watchCtx, cancel := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() { done <- ws.WatchResources(watchCtx, changes) }()
	select {
	case change := <-changes:
		assert.Equal(t, schema.Change{Action: eventschema.ChangeUpdate}, change, "it's watching")
	case err := <-done:
		// A backend which can't watch, such as on macOS without cgo, says
		// so, but one which can mustn't
		require.ErrorIs(t, err, llm.ErrNotImplemented)
		require.False(t, canWatch, "the backend should watch here")
		t.Skip("the backend doesn't watch here:", err)
	case <-time.After(10 * time.Second):
		t.Fatal("the watch didn't start")
	}

	require.NoError(t, os.WriteFile(filepath.Join(dir, "a.md"), []byte("# A"), 0o600))
	deadline := time.After(10 * time.Second)
wait:
	for {
		select {
		case change := <-changes:
			if change.URI == "file:///a.md" {
				assert.Contains(t, []eventschema.ChangeAction{eventschema.ChangeCreate, eventschema.ChangeUpdate}, change.Action)
				break wait
			}
		case <-deadline:
			t.Fatal("not told the file was created")
		}
	}

	// A folder which is created, and deleted, is said to be, by its URI
	require.NoError(t, os.Mkdir(filepath.Join(dir, "notes"), 0o700))
	waitFor := func(action eventschema.ChangeAction) {
		t.Helper()
		deadline := time.After(10 * time.Second)
		for {
			select {
			case change := <-changes:
				if change.URI == "file:///notes/" && change.Action == action {
					return
				}
			case <-deadline:
				t.Fatalf("not told the folder was %v", action)
			}
		}
	}
	waitFor(eventschema.ChangeCreate)
	require.NoError(t, os.Remove(filepath.Join(dir, "notes")))
	waitFor(eventschema.ChangeDelete)
	cancel()
	require.NoError(t, <-done)
}

func Test_Server(t *testing.T) {
	// The backend is served, as an MCP server, and is a workspace of its
	// client, in memory
	ctx := t.Context()
	dir := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "notes"), 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "notes", "a.md"), []byte("# A"), 0o600))
	srv, err := filer.NewServer("notes", "My notes", backend(t, dir))
	require.NoError(t, err)
	runCtx, cancel := context.WithCancel(ctx)
	ran := make(chan error, 1)
	go func() { ran <- srv.Run(runCtx, nil) }()
	t.Cleanup(func() {
		cancel()
		assert.NoError(t, <-ran)
	})

	c, err := client.New("memory://notes", client.WithTransport(srv.InMemoryTransport))
	require.NoError(t, err)
	require.NoError(t, c.Connect(ctx))
	t.Cleanup(func() { _ = c.Disconnect() })
	server, _ := c.Status()
	require.NotNil(t, server)
	assert.Equal(t, "notes", server.Name)
	assert.Equal(t, "My notes", server.Title)
	assert.True(t, c.HasExperimental(schema.Capability))

	ws, err := workspace.NewClient(c)
	require.NoError(t, err)
	list, err := ws.List(ctx, schema.ListRequest{})
	require.NoError(t, err)
	assert.Equal(t, []string{"file:///notes/"}, uris(list))
	list, err = ws.List(ctx, schema.ListRequest{Path: "notes"})
	require.NoError(t, err)
	assert.Equal(t, []string{"file:///notes/a.md"}, uris(list))
	resource, err := ws.Read(ctx, "file:///notes/a.md")
	require.NoError(t, err)
	data, err := llm.ReadAll(ctx, resource)
	require.NoError(t, err)
	assert.Equal(t, "# A", string(data))

	// A file's name, from its URI, isn't escaped
	require.NoError(t, os.WriteFile(filepath.Join(dir, "notes", "Come To Daddy.md"), []byte("# C"), 0o600))
	resource, err = ws.Read(ctx, "file:///notes/Come%20To%20Daddy.md")
	require.NoError(t, err)
	assert.Equal(t, "Come To Daddy.md", resource.Name())

	_, err = filer.NewServer("not a name", "", backend(t, dir))
	assert.ErrorIs(t, err, llm.ErrBadParameter)
}

func Test_Tree(t *testing.T) {
	// Its folders are listed on their own, under a folder, a page at a time,
	// with their paths, which they're listed by
	ctx := t.Context()
	dir := t.TempDir()
	for _, p := range []string{"a/x.md", "a/b/y.md", "a/b/c/z.md", "d/w.md", "top.md"} {
		require.NoError(t, os.MkdirAll(filepath.Join(dir, filepath.Dir(p)), 0o700))
		require.NoError(t, os.WriteFile(filepath.Join(dir, p), []byte("#"), 0o600))
	}
	ws, err := filer.New("code", backend(t, dir))
	require.NoError(t, err)
	var tree workspace.Tree = ws
	assert.True(t, tree.Tree())

	var paths []string
	req := schema.ListRequest{Recursive: true, Type: schema.FolderType, Limit: 2}
	for {
		list, err := ws.List(ctx, req)
		require.NoError(t, err)
		for _, r := range list.Body {
			assert.True(t, r.IsFolder(), r.URI)
			paths = append(paths, r.Path)
		}
		if list.Next == "" {
			break
		}
		req.Cursor = list.Next
	}
	assert.Equal(t, []string{"a", "a/b", "a/b/c", "d"}, paths)

	// A folder is listed by its path
	list, err := ws.List(ctx, schema.ListRequest{Path: "a/b"})
	require.NoError(t, err)
	assert.Equal(t, []string{"file:///a/b/c/", "file:///a/b/y.md"}, uris(list))
	assert.Equal(t, "a/b/y.md", list.Body[1].Path)
}

func Test_FilteredFolderDeleted(t *testing.T) {
	// A folder which is passed over, as only files are listed, is still
	// said to be deleted as a folder
	ctx := t.Context()
	dir := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "notes"), 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "a.md"), []byte("#"), 0o600))
	ws, err := filer.New("code", backend(t, dir))
	require.NoError(t, err)
	list, err := ws.List(ctx, schema.ListRequest{Type: "text/markdown; charset=utf-8"})
	require.NoError(t, err)
	for _, r := range list.Body {
		assert.False(t, r.IsFolder())
	}
	assert.Equal(t, "file:///notes/", filer.DeletedURI(ws, "/notes"))
}
