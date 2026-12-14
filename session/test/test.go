// Package test tests a store of sessions, which each of its implementations
// pass, so they behave the same
package test

import (
	"context"
	"encoding/json"
	"testing"
	"time"
	"uuid"

	// Packages
	llm "github.com/mutablelogic/go-llm"
	providerschema "github.com/mutablelogic/go-llm/provider/schema"
	registry "github.com/mutablelogic/go-llm/registry"
	schema "github.com/mutablelogic/go-llm/registry/schema"
	session "github.com/mutablelogic/go-llm/session"
	types "github.com/mutablelogic/go-server/pkg/types"
	assert "github.com/stretchr/testify/assert"
	require "github.com/stretchr/testify/require"
)

///////////////////////////////////////////////////////////////////////////////
// PUBLIC FUNCTIONS

// Store tests the store which each call of the function returns, which is a
// new one, with no sessions
func Store(t *testing.T, newStore func(t *testing.T) session.Store) {
	ctx := context.Background()

	t.Run("Empty", func(t *testing.T) {
		store := newStore(t)
		list, err := store.List(ctx, schema.SessionListRequest{})
		require.NoError(t, err)
		assert.Zero(t, list.Count)
		assert.Empty(t, list.Body)
		_, err = store.Get(ctx, uuid.New())
		assert.ErrorIs(t, err, llm.ErrNotFound)
		assert.ErrorIs(t, store.Exists(ctx, uuid.New()), llm.ErrNotFound)
	})

	t.Run("Create", func(t *testing.T) {
		// A session is created with a new identifier, or its own, which no
		// other session may have, and a serial of one
		store := newStore(t)
		created, err := store.Create(ctx, uuid.Nil(), Meta())
		require.NoError(t, err)
		assert.NotEqual(t, uuid.Nil(), created.ID)
		assert.Equal(t, uint64(1), created.Serial)
		assert.False(t, created.Created.IsZero())
		assert.True(t, created.Created.Equal(created.Modified))
		assert.Empty(t, created.Messages)
		assert.Equal(t, "Be brief", types.Value(created.System))

		id := uuid.New()
		own, err := store.Create(ctx, id, Meta())
		require.NoError(t, err)
		assert.Equal(t, id, own.ID)
		_, err = store.Create(ctx, id, Meta())
		assert.ErrorIs(t, err, llm.ErrConflict)
	})

	t.Run("Exists", func(t *testing.T) {
		// A session exists once it's created, until it's deleted
		store := newStore(t)
		created, err := store.Create(ctx, uuid.Nil(), Meta())
		require.NoError(t, err)
		require.NoError(t, store.Exists(ctx, created.ID))
		require.NoError(t, store.Delete(ctx, created.ID, created.Serial))
		assert.ErrorIs(t, store.Exists(ctx, created.ID), llm.ErrNotFound)
	})

	t.Run("Put", func(t *testing.T) {
		// A session, with its settings, messages and usage, is replaced, with
		// its serial one more, and when it was modified, keeping when it was
		// created
		store := newStore(t)
		created, err := store.Create(ctx, uuid.Nil(), Meta())
		require.NoError(t, err)
		created.Messages = Messages("Hi", "Hello")
		created.Messages[1].Tokens = 5
		created.Messages[1].Result = providerschema.ResultStop
		created.Usage = schema.SessionUsage{Usage: llm.Usage{InputTokens: 10, OutputTokens: 5}, Input: 4, Output: 5, Overhead: 6}
		created.Forgotten = 2
		created.Title = types.Ptr("Greetings")
		put, err := store.Put(ctx, created)
		require.NoError(t, err)
		assert.Equal(t, uint64(2), put.Serial)
		assert.True(t, put.Created.Equal(created.Created))
		assert.False(t, put.Modified.Before(created.Modified))

		got, err := store.Get(ctx, created.ID)
		require.NoError(t, err)
		assert.Equal(t, put.Serial, got.Serial)
		assert.True(t, put.Created.Equal(got.Created))
		assert.True(t, put.Modified.Equal(got.Modified))
		assert.Equal(t, "Be brief", types.Value(got.System))
		assert.Equal(t, "Greetings", types.Value(got.Title))
		assert.JSONEq(t, `0.5`, string(got.Opt["temperature"]))
		require.Len(t, got.Messages, 2)
		assert.Equal(t, "Hello", got.Messages[1].Text())
		assert.Equal(t, uint64(5), got.Messages[1].Tokens)
		assert.Equal(t, providerschema.ResultStop, got.Messages[1].Result)
		assert.Equal(t, put.Usage, got.Usage)
		assert.Equal(t, uint64(2), got.Forgotten)
	})

	t.Run("Messages", func(t *testing.T) {
		// Messages which are added, changed, or removed, anywhere in the
		// conversation, are stored as they are
		store := newStore(t)
		s, err := store.Create(ctx, uuid.Nil(), Meta())
		require.NoError(t, err)
		for _, texts := range [][]string{
			{"a", "b"},
			{"a", "b", "c", "d"},
			{"a", "B", "c", "d"},
			{"a", "B"},
			{"x", "y", "z"},
			{},
			{"again"},
		} {
			s.Messages = Messages(texts...)
			s, err = store.Put(ctx, s)
			require.NoError(t, err)
			got, err := store.Get(ctx, s.ID)
			require.NoError(t, err)
			assert.Equal(t, texts, textsOf(got.Messages))
			assert.Equal(t, texts, textsOf(s.Messages), "what's put is returned")
		}
	})

	t.Run("ListMessages", func(t *testing.T) {
		// A session's messages are listed as listMessages lists them, of
		// the role, of the context, which starts at the last marker whose
		// summary was written, from the offset, or from the end, and at most
		// the limit of them
		store := newStore(t)
		s, err := store.Create(ctx, uuid.Nil(), Meta())
		require.NoError(t, err)
		s.Messages = append(s.Messages, Messages("a", "b", "c")...)
		s.Messages = append(s.Messages, marker(providerschema.MarkerSummarized))
		s.Messages = append(s.Messages, Messages("d", "e")...)
		s.Messages = append(s.Messages, marker(providerschema.MarkerSummarized))
		s.Messages = append(s.Messages, Messages("f", "g", "h", "i")...)
		s.Messages = append(s.Messages, marker(providerschema.MarkerFailed), marker(providerschema.MarkerPending))
		s.Messages = append(s.Messages, Messages("j")...)
		s, err = store.Put(ctx, s)
		require.NoError(t, err)

		for _, role := range []string{"", "user", "assistant", "context", "tool"} {
			for _, context := range []bool{false, true} {
				for _, offset := range []int{0, 1, 3, 20, -1, -3, -20} {
					for _, limit := range []*uint{nil, types.Ptr(uint(0)), types.Ptr(uint(2)), types.Ptr(uint(100)), types.Ptr(^uint(0))} {
						req := schema.MessageListRequest{Role: role, Context: context, Offset: offset, Limit: limit}
						want := listMessages(s.Messages, req)
						got, err := store.ListMessages(ctx, s.ID, req)
						require.NoError(t, err, req.String())
						assert.Equal(t, want.Count, got.Count, req.String())
						assert.Equal(t, want.Offset, got.Offset, req.String())
						assert.Equal(t, textsOf(want.Body), textsOf(got.Body), req.String())
					}
				}
			}
		}

		// The context starts at the last marker whose summary was written
		got, err := store.ListMessages(ctx, s.ID, schema.MessageListRequest{Context: true})
		require.NoError(t, err)
		assert.Equal(t, uint(8), got.Count)
		require.NotNil(t, got.Body[0].Marker)
		assert.Equal(t, providerschema.MarkerSummarized, got.Body[0].Marker.Status)

		// A marker whose summary is written later starts the context then
		s.Messages[len(s.Messages)-2].Marker.Status = providerschema.MarkerSummarized
		s, err = store.Put(ctx, s)
		require.NoError(t, err)
		got, err = store.ListMessages(ctx, s.ID, schema.MessageListRequest{Context: true})
		require.NoError(t, err)
		assert.Equal(t, uint(2), got.Count)

		_, err = store.ListMessages(ctx, uuid.New(), schema.MessageListRequest{})
		assert.ErrorIs(t, err, llm.ErrNotFound)
	})

	t.Run("List", func(t *testing.T) {
		// Sessions are listed without their messages, most recently modified
		// first, from the offset, and at most the limit of them
		store := newStore(t)
		var ids []uuid.UUID
		for range 3 {
			s, err := store.Create(ctx, uuid.Nil(), Meta())
			require.NoError(t, err)
			ids = append(ids, s.ID)
			time.Sleep(time.Millisecond)
		}
		first, err := store.Get(ctx, ids[0])
		require.NoError(t, err)
		first.Messages = Messages("Hi")
		_, err = store.Put(ctx, first)
		require.NoError(t, err)

		list, err := store.List(ctx, schema.SessionListRequest{})
		require.NoError(t, err)
		assert.Equal(t, uint(3), list.Count)
		var listed []uuid.UUID
		for _, s := range list.Body {
			listed = append(listed, s.ID)
			assert.Empty(t, s.Messages)
			assert.Equal(t, "Be brief", types.Value(s.System))
		}
		assert.Equal(t, []uuid.UUID{ids[0], ids[2], ids[1]}, listed)

		page, err := store.List(ctx, schema.SessionListRequest{Offset: 1, Limit: types.Ptr(uint(1))})
		require.NoError(t, err)
		assert.Equal(t, uint(3), page.Count)
		require.Len(t, page.Body, 1)
		assert.Equal(t, ids[2], page.Body[0].ID)

		huge, err := store.List(ctx, schema.SessionListRequest{Limit: types.Ptr(^uint(0))})
		require.NoError(t, err)
		assert.Len(t, huge.Body, 3, "a limit which is more than an int is all of them")

		rest, err := store.List(ctx, schema.SessionListRequest{Offset: 2})
		require.NoError(t, err)
		require.Len(t, rest.Body, 1)
		assert.Equal(t, ids[1], rest.Body[0].ID)

		past, err := store.List(ctx, schema.SessionListRequest{Offset: 5})
		require.NoError(t, err)
		assert.Equal(t, uint(3), past.Count)
		assert.Empty(t, past.Body)
	})

	t.Run("Conflict", func(t *testing.T) {
		// A session is changed, or deleted, only as it was last seen
		store := newStore(t)
		created, err := store.Create(ctx, uuid.Nil(), Meta())
		require.NoError(t, err)
		_, err = store.Put(ctx, created)
		require.NoError(t, err)
		_, err = store.Put(ctx, created)
		assert.ErrorIs(t, err, llm.ErrConflict)
		assert.ErrorIs(t, store.Delete(ctx, created.ID, created.Serial), llm.ErrConflict)
		_, err = store.Put(ctx, schema.Session{ID: uuid.New()})
		assert.ErrorIs(t, err, llm.ErrNotFound)
	})

	t.Run("Delete", func(t *testing.T) {
		// A session, with its messages, is deleted, and a session which
		// isn't there is deleted already
		store := newStore(t)
		created, err := store.Create(ctx, uuid.Nil(), Meta())
		require.NoError(t, err)
		created.Messages = Messages("Hi")
		put, err := store.Put(ctx, created)
		require.NoError(t, err)
		require.NoError(t, store.Delete(ctx, put.ID, put.Serial))
		_, err = store.Get(ctx, put.ID)
		assert.ErrorIs(t, err, llm.ErrNotFound)
		assert.NoError(t, store.Delete(ctx, put.ID, put.Serial))

		// One created again, with the same identifier, has no messages
		again, err := store.Create(ctx, put.ID, Meta())
		require.NoError(t, err)
		got, err := store.Get(ctx, again.ID)
		require.NoError(t, err)
		assert.Empty(t, got.Messages)
	})

	t.Run("Snapshot", func(t *testing.T) {
		// A session which is returned doesn't share what's stored
		store := newStore(t)
		created, err := store.Create(ctx, uuid.Nil(), Meta())
		require.NoError(t, err)
		*created.System = "Changed"
		created.Opt["temperature"] = json.RawMessage(`1`)
		got, err := store.Get(ctx, created.ID)
		require.NoError(t, err)
		assert.Equal(t, "Be brief", types.Value(got.System))
		assert.JSONEq(t, `0.5`, string(got.Opt["temperature"]))
	})

	t.Run("Registry", func(t *testing.T) {
		// The registry creates, changes and deletes sessions in the store
		r, err := registry.New(registry.WithSessionStore(newStore(t)))
		require.NoError(t, err)
		meta := schema.SessionMeta{GeneratorMeta: schema.GeneratorMeta{System: types.Ptr("Be brief"), Opt: map[string]json.RawMessage{"temperature": json.RawMessage(`0.5`)}}}
		created, err := r.CreateSession(ctx, meta)
		require.NoError(t, err)
		updated, err := r.UpdateSession(ctx, created.ID, schema.SessionMeta{GeneratorMeta: schema.GeneratorMeta{Opt: map[string]json.RawMessage{"temperature": json.RawMessage(`null`)}}})
		require.NoError(t, err)
		assert.Empty(t, updated.Opt)
		_, err = r.DeleteSession(ctx, created.ID)
		require.NoError(t, err)
		_, err = r.GetSession(ctx, created.ID)
		assert.ErrorIs(t, err, llm.ErrNotFound)
	})
}

// Meta returns the settings of a session, which are new each time
func Meta() schema.SessionMeta {
	return schema.SessionMeta{GeneratorMeta: schema.GeneratorMeta{
		Model:  types.Ptr("ollama:llama3.2"),
		System: types.Ptr("Be brief"),
		Tools:  []string{"memory:*"},
		Opt:    map[string]json.RawMessage{"temperature": json.RawMessage(`0.5`)},
	}}
}

// Messages returns messages of the texts, from the user and the assistant
// in turn
func Messages(texts ...string) []providerschema.Message {
	messages := make([]providerschema.Message, 0, len(texts))
	for i, text := range texts {
		sender := "user"
		if i%2 == 1 {
			sender = "assistant"
		}
		messages = append(messages, providerschema.Message{MessageMeta: providerschema.MessageMeta{Sender: sender, Content: []providerschema.ContentBlock{{Text: types.Ptr(text)}}}})
	}
	return messages
}

///////////////////////////////////////////////////////////////////////////////
// PRIVATE FUNCTIONS

// listMessages returns the messages which the request selects, as a
// store's ListMessages does, of all of them, which it's compared with: of the role, when it has one, of the conversation's
// context only, when it's asked for, which is from its last marker whose
// summary was written, from the offset, or, when that's negative, that many
// from the end, and at most the limit of them, with how many there are, and
// the offset they start at, from the start
func listMessages(messages []providerschema.Message, req schema.MessageListRequest) schema.MessageList {
	if req.Context {
		messages = messages[session.ContextStart(messages):]
	}
	body := make([]providerschema.Message, 0, len(messages))
	for _, message := range messages {
		if req.Role == "" || message.Role() == req.Role {
			body = append(body, message)
		}
	}
	count := len(body)
	offset := session.Offset(req.Offset, uint(count))
	body = body[offset:]
	if req.Limit != nil && *req.Limit < uint(len(body)) {
		// Compared unsigned, so a limit which is more than an int doesn't
		// overflow
		body = body[:*req.Limit]
	}
	list := schema.MessageList{MessageListRequest: req, Count: uint(count), Body: body}
	list.Offset = offset
	return list
}

// marker returns a marker of the status, of the context role
func marker(status providerschema.MarkerStatus) providerschema.Message {
	return providerschema.Message{MessageMeta: providerschema.MessageMeta{Sender: "context"}, Marker: &providerschema.Marker{ID: uuid.New(), Reason: "asked", Status: status}}
}

// textsOf returns the texts of the messages, and of markers, their status
func textsOf(messages []providerschema.Message) []string {
	texts := make([]string, 0, len(messages))
	for _, message := range messages {
		if message.Marker != nil {
			texts = append(texts, "marker:"+string(message.Marker.Status))
		} else {
			texts = append(texts, message.Text())
		}
	}
	return texts
}
