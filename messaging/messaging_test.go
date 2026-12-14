package messaging_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
	"uuid"

	// Packages
	llm "github.com/mutablelogic/go-llm"
	messaging "github.com/mutablelogic/go-llm/messaging"
	schema "github.com/mutablelogic/go-llm/messaging/schema"
	toolkit "github.com/mutablelogic/go-llm/toolkit"
	assert "github.com/stretchr/testify/assert"
	require "github.com/stretchr/testify/require"
	attribute "go.opentelemetry.io/otel/attribute"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	tracetest "go.opentelemetry.io/otel/sdk/trace/tracetest"
	trace "go.opentelemetry.io/otel/trace"
)

///////////////////////////////////////////////////////////////////////////////
// FAKE PROVIDER

// fake is a provider whose messages are sent to it by the test, and which
// keeps what it's sent
type fake struct {
	name     string
	incoming chan messaging.Message
	mu       sync.Mutex
	sent     map[string][]string
	ids      int
	linkErr  error // Why it can't make a link, when it can't
}

func newFake(name string) *fake {
	return &fake{name: name, incoming: make(chan messaging.Message), sent: make(map[string][]string)}
}

func (f *fake) Name() string { return f.name }

func (f *fake) Link(_ context.Context, code string) (string, error) {
	if f.linkErr != nil {
		return "", f.linkErr
	}
	return "https://example.com/" + f.name + "?start=" + code, nil
}

// Private chats, of the fake, are those whose addresses don't start with
// a hyphen, as Telegram's are

func (f *fake) Receive(ctx context.Context, fn func(context.Context, messaging.Message) error) error {
	for {
		select {
		case <-ctx.Done():
			return nil
		case m := <-f.incoming:
			_ = fn(ctx, m)
		}
	}
}

func (f *fake) Send(_ context.Context, address, text string) ([]messaging.Sent, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sent[address] = append(f.sent[address], text)
	f.ids++
	return []messaging.Sent{{ID: strconv.Itoa(f.ids), Text: true}}, nil
}

func (f *fake) messages(address string) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.sent[address]...)
}

// code returns the code of a link
func code(t *testing.T, link string) string {
	t.Helper()
	u, err := url.Parse(link)
	require.NoError(t, err)
	return u.Query().Get("start")
}

// session is a session, for the tools
type session uuid.UUID

func (s session) ID() uuid.UUID                   { return uuid.UUID(s) }
func (session) Logger() *slog.Logger              { return slog.New(slog.DiscardHandler) }
func (session) Progress(float64, float64, string) {}
func (session) Usage(llm.Usage)                   {}

///////////////////////////////////////////////////////////////////////////////
// TESTS

func Test_Messaging_Connect(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	provider := newFake("fake")
	chats := make(chan string, 4)
	m, err := messaging.New(messaging.NewStore(), messaging.WithProvider(provider), messaging.WithChat(func(_ context.Context, channel schema.Channel, message messaging.Message, _ func(string)) error {
		chats <- channel.Session.String() + ":" + message.Text
		return nil
	}))
	require.NoError(t, err)
	go m.Run(ctx, nil)

	id := uuid.New()
	link, expires, err := m.Connect(ctx, id, "")
	require.NoError(t, err)
	assert.True(t, strings.HasPrefix(link, "https://example.com/fake?start="))
	assert.WithinDuration(t, time.Now().Add(messaging.CodeExpiry), expires, time.Minute)

	// A message from a chat which isn't connected is ignored
	provider.incoming <- messaging.Message{Address: "1", Text: "hello"}

	// The link connects the chat, once
	provider.incoming <- messaging.Message{Address: "1", Title: "David", Code: code(t, link), Text: "/start"}
	provider.incoming <- messaging.Message{Address: "2", Code: code(t, link), Text: "/start"}
	assert.Eventually(t, func() bool { return len(provider.messages("2")) == 1 }, time.Second, 10*time.Millisecond)
	assert.Equal(t, []string{"Connected. Your messages here now go to your assistant, and its replies come here."}, provider.messages("1"))
	assert.Contains(t, provider.messages("2")[0], "expired")

	channels, err := m.List(ctx, id)
	require.NoError(t, err)
	require.Len(t, channels, 1)
	assert.Equal(t, "fake", channels[0].Provider)
	assert.Equal(t, "1", channels[0].Address)
	assert.Equal(t, "David", channels[0].Title)

	// A message from the connected chat is sent to its session
	provider.incoming <- messaging.Message{Address: "1", Text: "hello"}
	select {
	case got := <-chats:
		assert.Equal(t, id.String()+":hello", got)
	case <-time.After(time.Second):
		t.Fatal("message not sent to the session")
	}
	select {
	case got := <-chats:
		t.Fatalf("unexpected message %q", got)
	default:
	}
}

func Test_Messaging_Reply(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	provider := newFake("fake")
	m, err := messaging.New(messaging.NewStore(), messaging.WithProvider(provider))
	require.NoError(t, err)
	go m.Run(ctx, nil)

	// Two chats, connected to one session
	id := uuid.New()
	for _, address := range []string{"1", "2"} {
		link, _, err := m.Connect(ctx, id, "fake")
		require.NoError(t, err)
		provider.incoming <- messaging.Message{Address: address, Code: code(t, link)}
	}
	require.Eventually(t, func() bool {
		return len(provider.messages("1")) == 1 && len(provider.messages("2")) == 1
	}, time.Second, 10*time.Millisecond)

	// A reply goes to both, and a session without channels is fine
	require.NoError(t, m.Reply(ctx, id, messaging.Outgoing{Text: "It's sunny"}))
	require.NoError(t, m.Reply(ctx, uuid.New(), messaging.Outgoing{Text: "Nobody hears this"}))
	assert.Equal(t, "It's sunny", provider.messages("1")[1])
	assert.Equal(t, "It's sunny", provider.messages("2")[1])

	// Send to one channel
	channels, err := m.List(ctx, id)
	require.NoError(t, err)
	sent, err := m.Send(ctx, id, messaging.Outgoing{Text: "Just you"}, channels[0].ID)
	require.NoError(t, err)
	assert.Len(t, sent, 1)

	// Another session's channel can't be sent to
	_, err = m.Send(ctx, uuid.New(), messaging.Outgoing{Text: "No"}, channels[0].ID)
	assert.ErrorIs(t, err, llm.ErrNotFound)

	// Disconnect it, and delete the session's others
	_, err = m.Disconnect(ctx, channels[0].ID)
	require.NoError(t, err)
	n, err := m.DeleteSession(ctx, id)
	require.NoError(t, err)
	assert.Equal(t, 1, n)
	channels, err = m.List(ctx, uuid.Nil())
	require.NoError(t, err)
	assert.Empty(t, channels)
}

func Test_Messaging_Move(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	provider := newFake("fake")
	m, err := messaging.New(messaging.NewStore(), messaging.WithProvider(provider))
	require.NoError(t, err)
	go m.Run(ctx, nil)

	// A chat connected to a second session moves to it
	first, second := uuid.New(), uuid.New()
	for _, id := range []uuid.UUID{first, second} {
		link, _, err := m.Connect(ctx, id, "")
		require.NoError(t, err)
		provider.incoming <- messaging.Message{Address: "1", Code: code(t, link)}
	}
	assert.Eventually(t, func() bool { return len(provider.messages("1")) == 2 }, time.Second, 10*time.Millisecond)
	channels, err := m.List(ctx, uuid.Nil())
	require.NoError(t, err)
	require.Len(t, channels, 1)
	assert.Equal(t, second, channels[0].Session)
}

func Test_Messaging_Errors(t *testing.T) {
	ctx := context.Background()
	_, err := messaging.New(nil)
	assert.ErrorIs(t, err, llm.ErrBadParameter)
	_, err = messaging.New(messaging.NewStore(), messaging.WithProvider(newFake("a")), messaging.WithProvider(newFake("a")))
	assert.ErrorIs(t, err, llm.ErrConflict)

	m, err := messaging.New(messaging.NewStore(), messaging.WithProvider(newFake("a")), messaging.WithProvider(newFake("b")))
	require.NoError(t, err)
	assert.Equal(t, []string{"a", "b"}, m.Providers())
	_, _, err = m.Connect(ctx, uuid.New(), "")
	assert.ErrorIs(t, err, llm.ErrBadParameter)
	_, _, err = m.Connect(ctx, uuid.New(), "c")
	assert.ErrorIs(t, err, llm.ErrNotFound)
	_, _, err = m.Connect(ctx, uuid.Nil(), "a")
	assert.ErrorIs(t, err, llm.ErrBadParameter)
	_, err = m.Send(ctx, uuid.New(), messaging.Outgoing{Text: ""})
	assert.ErrorIs(t, err, llm.ErrBadParameter)
	_, err = m.Send(ctx, uuid.New(), messaging.Outgoing{Text: "hello"})
	assert.ErrorIs(t, err, llm.ErrNotFound)
}

func Test_Messaging_Tools(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	provider := newFake("fake")
	m, err := messaging.New(messaging.NewStore(), messaging.WithProvider(provider))
	require.NoError(t, err)
	go m.Run(ctx, nil)
	assert.Contains(t, m.SystemPrompt(), "(fake)")

	tools := make(map[string]llm.Tool)
	for _, tool := range m.Tools() {
		tools[tool.Name()] = tool
	}
	require.Len(t, tools, 4)

	// Without a session, the tools fail
	_, err = tools["list"].Run(ctx, nil)
	assert.ErrorIs(t, err, llm.ErrBadParameter)

	// Connect, in a session
	id := uuid.New()
	sctx := toolkit.WithSession(ctx, session(id))
	result, err := tools["connect"].Run(sctx, json.RawMessage(`{}`))
	require.NoError(t, err)
	link := toMap(t, result)["link"].(string)
	provider.incoming <- messaging.Message{Address: "1", Title: "David", Code: code(t, link)}
	assert.Eventually(t, func() bool { return len(provider.messages("1")) == 1 }, time.Second, 10*time.Millisecond)

	// List
	result, err = tools["list"].Run(sctx, nil)
	require.NoError(t, err)
	list := toMap(t, result)
	assert.EqualValues(t, 1, list["count"])
	channel := list["channels"].([]any)[0].(map[string]any)
	assert.Equal(t, "David", channel["chat"])

	// Send
	_, err = tools["send"].Run(sctx, json.RawMessage(`{"text":"Hello from the assistant"}`))
	require.NoError(t, err)
	assert.Equal(t, "Hello from the assistant", provider.messages("1")[1])

	// Another session can't disconnect it, and this one can
	_, err = tools["disconnect"].Run(toolkit.WithSession(ctx, session(uuid.New())), json.RawMessage(`{"id":"`+channel["id"].(string)+`"}`))
	assert.ErrorIs(t, err, llm.ErrNotFound)
	_, err = tools["disconnect"].Run(sctx, json.RawMessage(`{"id":"`+channel["id"].(string)+`"}`))
	require.NoError(t, err)
	_, err = tools["send"].Run(sctx, json.RawMessage(`{"text":"Anyone?"}`))
	assert.True(t, errors.Is(err, llm.ErrNotFound))
}

// toMap returns the result, as JSON decodes it
func toMap(t *testing.T, v any) map[string]any {
	t.Helper()
	data, err := json.Marshal(v)
	require.NoError(t, err)
	var result map[string]any
	require.NoError(t, json.Unmarshal(data, &result))
	return result
}

func Test_Messaging_DeletedSession(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	provider := newFake("fake")
	var mu sync.Mutex
	deleted := map[uuid.UUID]bool{}
	exists := func(_ context.Context, id uuid.UUID) error {
		mu.Lock()
		defer mu.Unlock()
		if deleted[id] {
			return llm.ErrNotFound.Withf("session %q", id)
		}
		return nil
	}
	m, err := messaging.New(messaging.NewStore(), messaging.WithProvider(provider), messaging.WithSessions(exists), messaging.WithChat(func(context.Context, schema.Channel, messaging.Message, func(string)) error {
		return llm.ErrNotFound.With("model not found")
	}))
	require.NoError(t, err)
	go m.Run(ctx, nil)

	// A chat connected to a session
	id := uuid.New()
	link, _, err := m.Connect(ctx, id, "")
	require.NoError(t, err)
	provider.incoming <- messaging.Message{Address: "1", Code: code(t, link)}
	require.Eventually(t, func() bool { return len(provider.messages("1")) == 1 }, time.Second, 10*time.Millisecond)

	// A message which can't be answered, as the model isn't found, keeps the
	// channel, as its session exists
	provider.incoming <- messaging.Message{Address: "1", Text: "hello"}
	require.Eventually(t, func() bool { return len(provider.messages("1")) == 2 }, time.Second, 10*time.Millisecond)
	assert.Contains(t, provider.messages("1")[1], "model not found")
	channels, err := m.List(ctx, id)
	require.NoError(t, err)
	assert.Len(t, channels, 1)

	// Once the session is deleted, a link made before can't connect a chat
	link, _, err = m.Connect(ctx, id, "")
	require.NoError(t, err)
	mu.Lock()
	deleted[id] = true
	mu.Unlock()
	provider.incoming <- messaging.Message{Address: "2", Code: code(t, link)}
	require.Eventually(t, func() bool { return len(provider.messages("2")) == 1 }, time.Second, 10*time.Millisecond)
	assert.Contains(t, provider.messages("2")[0], "expired")

	// and a message from its channel disconnects it
	provider.incoming <- messaging.Message{Address: "1", Text: "hello?"}
	require.Eventually(t, func() bool { return len(provider.messages("1")) == 3 }, time.Second, 10*time.Millisecond)
	assert.Contains(t, provider.messages("1")[2], "deleted")
	channels, err = m.List(ctx, uuid.Nil())
	require.NoError(t, err)
	assert.Empty(t, channels)
}

func Test_Messaging_DeleteSessionForgetsLinks(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	provider := newFake("fake")
	m, err := messaging.New(messaging.NewStore(), messaging.WithProvider(provider))
	require.NoError(t, err)
	go m.Run(ctx, nil)

	// A link for a session which is deleted, with no channels, is forgotten
	id := uuid.New()
	link, _, err := m.Connect(ctx, id, "")
	require.NoError(t, err)
	n, err := m.DeleteSession(ctx, id)
	require.NoError(t, err)
	assert.Zero(t, n)
	provider.incoming <- messaging.Message{Address: "1", Code: code(t, link)}
	require.Eventually(t, func() bool { return len(provider.messages("1")) == 1 }, time.Second, 10*time.Millisecond)
	assert.Contains(t, provider.messages("1")[0], "expired")
}

// fileFake is a provider which can send files, which keeps them, with
// their captions
type fileFake struct {
	*fake
	files []string
}

func (f *fileFake) SendFile(_ context.Context, address string, file messaging.File, open func() (io.ReadCloser, error), caption string) ([]messaging.Sent, error) {
	content, err := open()
	if err != nil {
		return nil, err
	}
	defer content.Close()
	data, err := io.ReadAll(content)
	if err != nil {
		return nil, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.files = append(f.files, address+":"+file.Name+":"+string(data)+":"+caption)
	f.ids++
	return []messaging.Sent{{ID: strconv.Itoa(f.ids), File: file.Name, Caption: caption != ""}}, nil
}

func Test_Messaging_Files(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	// The session's files
	id := uuid.New()
	files := map[string]messaging.File{
		"resource:///image":         {URI: "resource:///image", Name: "chart.png", Type: "image/png"},
		"resource:///audio":         {URI: "resource:///audio", Name: "speech.ogg", Type: "audio/ogg"},
		"resource://files/film.mkv": {URI: "resource://files/film.mkv", Name: "film.mkv", Type: "video/x-matroska", URL: "https://example.com/api/llm/workspace/files/content?uri=film"},
	}
	open := func(_ context.Context, session uuid.UUID, uri string) (messaging.File, io.ReadCloser, error) {
		file, ok := files[uri]
		if !ok || session != id {
			return messaging.File{}, nil, llm.ErrNotFound.Withf("file %q", uri)
		}
		if file.URL != "" {
			return file, nil, nil
		}
		return file, io.NopCloser(strings.NewReader(file.Name)), nil
	}
	connect := func(t *testing.T, m *messaging.Messaging, provider *fake) {
		t.Helper()
		go m.Run(ctx, nil)
		link, _, err := m.Connect(ctx, id, "")
		require.NoError(t, err)
		provider.incoming <- messaging.Message{Address: "1", Code: code(t, link)}
		require.Eventually(t, func() bool { return len(provider.messages("1")) == 1 }, time.Second, 10*time.Millisecond)
	}

	t.Run("Caption", func(t *testing.T) {
		// The text is an image's caption, when it's first
		provider := &fileFake{fake: newFake("fake")}
		m, err := messaging.New(messaging.NewStore(), messaging.WithProvider(provider), messaging.WithFiles(open))
		require.NoError(t, err)
		connect(t, m, provider.fake)
		require.NoError(t, m.Reply(ctx, id, messaging.Outgoing{Text: "Here it is", Files: []string{"resource:///image", "resource:///audio"}}))
		assert.Len(t, provider.messages("1"), 1, "no message, other than the one it was connected with")
		assert.Equal(t, []string{"1:chart.png:chart.png:Here it is", "1:speech.ogg:speech.ogg:"}, provider.files)
	})

	t.Run("Link", func(t *testing.T) {
		// A file with a link is sent as it, in the text, rather than
		// uploaded, after the others
		provider := &fileFake{fake: newFake("fake")}
		m, err := messaging.New(messaging.NewStore(), messaging.WithProvider(provider), messaging.WithFiles(open))
		require.NoError(t, err)
		connect(t, m, provider.fake)
		require.NoError(t, m.Reply(ctx, id, messaging.Outgoing{Text: "Here it is", Files: []string{"resource://files/film.mkv"}}))
		assert.Empty(t, provider.files, "not uploaded")
		messages := provider.messages("1")
		require.Len(t, messages, 2)
		assert.Contains(t, messages[1], "Here it is")
		assert.Contains(t, messages[1], "[film.mkv](https://example.com/api/llm/workspace/files/content?uri=film)")
	})

	t.Run("Links", func(t *testing.T) {
		// The text's links, such as the send tool's, are as WithLinks
		// changes them
		provider := &fileFake{fake: newFake("fake")}
		m, err := messaging.New(messaging.NewStore(), messaging.WithProvider(provider), messaging.WithFiles(open), messaging.WithLinks(func(text string) string {
			return strings.ReplaceAll(text, "resource://files/film.mkv", "https://example.com/film")
		}))
		require.NoError(t, err)
		connect(t, m, provider.fake)
		_, err = m.Send(ctx, id, messaging.Outgoing{Text: "Watch [the film](resource://files/film.mkv)"})
		require.NoError(t, err)
		messages := provider.messages("1")
		require.Len(t, messages, 2)
		assert.Contains(t, messages[1], "[the film](https://example.com/film)")
	})

	t.Run("Voice caption", func(t *testing.T) {
		// The text is the caption of the first file, whatever it is, such
		// as a voice message, and a file which can't be opened is an error,
		// after the others are sent
		provider := &fileFake{fake: newFake("fake")}
		m, err := messaging.New(messaging.NewStore(), messaging.WithProvider(provider), messaging.WithFiles(open))
		require.NoError(t, err)
		connect(t, m, provider.fake)
		err = m.Reply(ctx, id, messaging.Outgoing{Text: "Listen", Files: []string{"resource:///audio", "resource:///gone"}})
		assert.ErrorIs(t, err, llm.ErrNotFound)
		assert.Len(t, provider.messages("1"), 1, "no message, other than the one it was connected with")
		assert.Equal(t, []string{"1:speech.ogg:speech.ogg:Listen"}, provider.files)

		// and the text is sent, when no file can be opened
		require.Error(t, m.Reply(ctx, id, messaging.Outgoing{Text: "Still here", Files: []string{"resource:///gone"}}))
		assert.Equal(t, "Still here", provider.messages("1")[1])

		// Files alone are sent, without text
		require.NoError(t, m.Reply(ctx, id, messaging.Outgoing{Files: []string{"resource:///image"}}))
		assert.Len(t, provider.files, 2)
		assert.Len(t, provider.messages("1"), 2)
	})

	t.Run("Receipts", func(t *testing.T) {
		// What's sent is each message, in order, by its identifier, with
		// what it was, and a file which couldn't be sent is an error of the
		// channel, beside what was
		provider := &fileFake{fake: newFake("fake")}
		m, err := messaging.New(messaging.NewStore(), messaging.WithProvider(provider), messaging.WithFiles(open))
		require.NoError(t, err)
		connect(t, m, provider.fake)
		deliveries, err := m.Send(ctx, id, messaging.Outgoing{Text: "Listen", Files: []string{"resource:///audio", "resource:///gone", "resource:///image"}})
		require.NoError(t, err)
		require.Len(t, deliveries, 1)
		assert.Equal(t, []messaging.Sent{{ID: "2", File: "speech.ogg", Caption: true}, {ID: "3", File: "chart.png"}}, deliveries[0].Messages)
		assert.ErrorIs(t, deliveries[0].Err, llm.ErrNotFound)

		// The tool says so too, with a count of each chat's messages
		tools := make(map[string]llm.Tool)
		for _, tool := range m.Tools() {
			tools[tool.Name()] = tool
		}
		result, err := tools["send"].Run(toolkit.WithSession(ctx, session(id)), json.RawMessage(`{"text":"Look","files":["resource:///image","resource:///gone"]}`))
		require.NoError(t, err, "something was sent")
		output := toMap(t, result)
		sent := output["sent"].([]any)[0].(map[string]any)
		assert.EqualValues(t, 1, sent["count"])
		assert.Equal(t, []any{map[string]any{"id": "4", "file": "chart.png", "caption": true}}, sent["messages"])
		assert.Contains(t, sent["error"], "resource:///gone")

		// and it's an error, when nothing was sent
		_, err = tools["send"].Run(toolkit.WithSession(ctx, session(id)), json.RawMessage(`{"files":["resource:///gone"]}`))
		assert.ErrorIs(t, err, llm.ErrNotFound)
	})

	t.Run("Text only", func(t *testing.T) {
		// A provider which can't send files is sent the text
		provider := newFake("fake")
		m, err := messaging.New(messaging.NewStore(), messaging.WithProvider(provider), messaging.WithFiles(open))
		require.NoError(t, err)
		connect(t, m, provider)
		require.NoError(t, m.Reply(ctx, id, messaging.Outgoing{Text: "Here it is", Files: []string{"resource:///image"}}))
		assert.Equal(t, "Here it is", provider.messages("1")[1])
		require.NoError(t, m.Reply(ctx, id, messaging.Outgoing{Files: []string{"resource:///image"}}))
		assert.Len(t, provider.messages("1"), 2)
	})
}

func Test_Messaging_Attachments(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	provider := newFake("fake")
	got := make(chan messaging.Message, 1)
	m, err := messaging.New(messaging.NewStore(), messaging.WithProvider(provider), messaging.WithChat(func(_ context.Context, _ schema.Channel, message messaging.Message, _ func(string)) error {
		got <- message
		return nil
	}))
	require.NoError(t, err)
	go m.Run(ctx, nil)
	link, _, err := m.Connect(ctx, uuid.New(), "")
	require.NoError(t, err)
	provider.incoming <- messaging.Message{Address: "1", Code: code(t, link)}

	// A message with a file, and no text, such as a voice message, is sent
	// to the session
	voice := messaging.Attachment{Name: "voice.ogg", Type: "audio/ogg"}
	provider.incoming <- messaging.Message{Address: "1", Attachments: []messaging.Attachment{voice}}
	select {
	case message := <-got:
		require.Len(t, message.Attachments, 1)
		assert.Equal(t, "voice.ogg", message.Attachments[0].Name)
	case <-time.After(time.Second):
		t.Fatal("a message with only a file wasn't sent to the session")
	}
}

func Test_Messaging_SessionPrompt(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	provider := newFake("telegram")
	m, err := messaging.New(messaging.NewStore(), messaging.WithProvider(provider))
	require.NoError(t, err)
	go m.Run(ctx, nil)

	// Nothing is added for a conversation with no chats, and the general
	// prompt doesn't say how to speak, or transcribe
	id := uuid.New()
	assert.Empty(t, m.SessionPrompt(ctx, id))
	assert.NotContains(t, m.SystemPrompt(), "voice-note")
	assert.NotContains(t, m.SystemPrompt(), "llm:transcribe")

	// One with chats is told they're connected, by their names, and to speak
	// voice notes, and transcribe voice messages
	for _, address := range []string{"1", "2"} {
		link, _, err := m.Connect(ctx, id, "")
		require.NoError(t, err)
		title := map[string]string{"1": "David", "2": "Family"}[address]
		provider.incoming <- messaging.Message{Address: address, Title: title, Code: code(t, link)}
		require.Eventually(t, func() bool { return len(provider.messages(address)) == 1 }, time.Second, 10*time.Millisecond)
	}
	prompt := m.SessionPrompt(ctx, id)
	assert.Contains(t, prompt, `This conversation is connected to Telegram ("David") and Telegram ("Family")`)
	assert.Contains(t, prompt, "`voice-note`")
	assert.Contains(t, prompt, "`llm:transcribe`")
	assert.Empty(t, m.SessionPrompt(ctx, uuid.New()), "another conversation's chats aren't its")
}

func Test_Messaging_ConnectUnreachable(t *testing.T) {
	// A provider which can't make a link, such as while it's rate limited,
	// says why
	ctx := context.Background()
	provider := newFake("fake")
	provider.linkErr = llm.ErrServiceUnavailable.With("Too Many Requests: retry after 32")
	m, err := messaging.New(messaging.NewStore(), messaging.WithProvider(provider))
	require.NoError(t, err)
	_, _, err = m.Connect(ctx, uuid.New(), "")
	require.ErrorIs(t, err, llm.ErrServiceUnavailable)
	assert.Contains(t, err.Error(), "retry after 32")

	// Once it can, it does
	provider.linkErr = nil
	link, _, err := m.Connect(ctx, uuid.New(), "")
	require.NoError(t, err)
	assert.NotEmpty(t, code(t, link))
}

func Test_Messaging_Tracing(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	recorder := tracetest.NewSpanRecorder()
	tracer := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(recorder)).Tracer("test")
	provider := newFake("fake")
	chatted := make(chan trace.SpanContext, 1)
	m, err := messaging.New(messaging.NewStore(), messaging.WithTracer(tracer), messaging.WithProvider(provider), messaging.WithChat(func(ctx context.Context, _ schema.Channel, _ messaging.Message, _ func(string)) error {
		chatted <- trace.SpanContextFromContext(ctx)
		return nil
	}))
	require.NoError(t, err)
	go m.Run(ctx, nil)

	link, _, err := m.Connect(ctx, uuid.New(), "")
	require.NoError(t, err)
	provider.incoming <- messaging.Message{Address: "1", Code: code(t, link), Text: "/start"}
	provider.incoming <- messaging.Message{Address: "1", Text: "hello"}

	// The message is chatted in the span which handles it, which is in the
	// trace of when it was received
	var chat trace.SpanContext
	select {
	case chat = <-chatted:
	case <-time.After(time.Second):
		t.Fatal("message not sent to the session")
	}
	var received, handle sdktrace.ReadOnlySpan
	assert.Eventually(t, func() bool {
		received, handle = nil, nil
		for _, span := range recorder.Ended() {
			switch {
			case span.Name() == "messaging.Received" && span.SpanContext().TraceID() == chat.TraceID():
				received = span
			case span.Name() == "messaging.Handle":
				handle = span
			}
		}
		return received != nil && handle != nil
	}, time.Second, 10*time.Millisecond)
	assert.Equal(t, chat.SpanID(), handle.SpanContext().SpanID())
	assert.Equal(t, received.SpanContext().SpanID(), handle.Parent().SpanID())
	assert.Contains(t, received.Attributes(), attribute.String("arg.address", "1"))
}

func Test_Messaging_Position(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	provider := newFake("fake")
	chats := make(chan messaging.Message, 2)
	positions := make(chan string, 2)
	m, err := messaging.New(messaging.NewStore(), messaging.WithProvider(provider), messaging.WithChat(func(_ context.Context, _ schema.Channel, message messaging.Message, _ func(string)) error {
		chats <- message
		return nil
	}), messaging.WithPosition(func(_ context.Context, channel schema.Channel, position messaging.Position) error {
		positions <- fmt.Sprintf("%s %s %v,%v", channel.Provider, channel.Session, position.Lat, position.Lon)
		return nil
	}))
	require.NoError(t, err)
	go m.Run(ctx, nil)
	id := uuid.New()
	link, _, err := m.Connect(ctx, id, "")
	require.NoError(t, err)
	provider.incoming <- messaging.Message{Address: "1", Code: code(t, link)}

	// A position, alone, sets where the person is, for the chat's session,
	// and isn't sent to it
	provider.incoming <- messaging.Message{Address: "1", Position: &messaging.Position{Lat: 38.71, Lon: -9.13}}
	select {
	case position := <-positions:
		assert.Equal(t, "fake "+id.String()+" 38.71,-9.13", position)
	case <-time.After(time.Second):
		t.Fatal("the position wasn't set")
	}

	// A message after it is sent, and it wasn't
	provider.incoming <- messaging.Message{Address: "1", Text: "hello"}
	select {
	case message := <-chats:
		assert.Equal(t, "hello", message.Text)
	case <-time.After(time.Second):
		t.Fatal("the message wasn't sent")
	}

	// A chat which isn't connected doesn't set it
	provider.incoming <- messaging.Message{Address: "2", Position: &messaging.Position{Lat: 52.52, Lon: 13.4}}
	select {
	case position := <-positions:
		t.Fatal("set from a chat which isn't connected:", position)
	case <-time.After(100 * time.Millisecond):
	}

	_, err = messaging.New(messaging.NewStore(), messaging.WithPosition(nil))
	assert.ErrorIs(t, err, llm.ErrBadParameter)
}

func Test_Messaging_SlowPosition(t *testing.T) {
	// A position which takes a while to set doesn't keep another chat's
	// messages waiting, and the chat's own message after it waits its turn
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	provider := newFake("fake")
	chats := make(chan string, 4)
	release := make(chan struct{})
	m, err := messaging.New(messaging.NewStore(), messaging.WithProvider(provider), messaging.WithChat(func(_ context.Context, _ schema.Channel, message messaging.Message, _ func(string)) error {
		chats <- message.Address + ":" + message.Text
		return nil
	}), messaging.WithPosition(func(context.Context, schema.Channel, messaging.Position) error {
		<-release
		return nil
	}))
	require.NoError(t, err)
	go m.Run(ctx, nil)
	for _, address := range []string{"1", "2"} {
		link, _, err := m.Connect(ctx, uuid.New(), "")
		require.NoError(t, err)
		provider.incoming <- messaging.Message{Address: address, Code: code(t, link)}
	}

	provider.incoming <- messaging.Message{Address: "1", Position: &messaging.Position{Lat: 38.71, Lon: -9.13}}
	provider.incoming <- messaging.Message{Address: "1", Text: "after"}
	provider.incoming <- messaging.Message{Address: "2", Text: "other"}
	select {
	case got := <-chats:
		assert.Equal(t, "2:other", got)
	case <-time.After(time.Second):
		t.Fatal("another chat's message waited for the position")
	}
	close(release)
	select {
	case got := <-chats:
		assert.Equal(t, "1:after", got)
	case <-time.After(time.Second):
		t.Fatal("the chat's message wasn't sent after its position")
	}
}

// placeFake is a provider which can send places, which it records, as a
// message of the place's name, and address
type placeFake struct {
	*fake
}

func (f placeFake) SendPlace(_ context.Context, address string, place messaging.Place) ([]messaging.Sent, error) {
	return f.Send(context.Background(), address, fmt.Sprintf("place %s, %s, %v,%v", place.Name, place.Address, place.Lat, place.Lon))
}

func Test_Messaging_Places(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	provider := placeFake{newFake("fake")}
	plain := newFake("plain")
	m, err := messaging.New(messaging.NewStore(), messaging.WithProvider(provider), messaging.WithProvider(plain), messaging.WithPlaces(func(_ context.Context, lat, lon float64) (string, error) {
		return fmt.Sprintf("area of %v,%v", lat, lon), nil
	}))
	require.NoError(t, err)
	go m.Run(ctx, nil)
	id := uuid.New()
	for _, p := range []*fake{provider.fake, plain} {
		link, _, err := m.Connect(ctx, id, p.name)
		require.NoError(t, err)
		p.incoming <- messaging.Message{Address: "1", Code: code(t, link)}
	}
	require.Eventually(t, func() bool {
		return len(provider.messages("1")) == 1 && len(plain.messages("1")) == 1
	}, time.Second, 10*time.Millisecond)

	// A reply's places are links to OpenStreetMap, and are sent after it,
	// with their areas, by a provider which can send them
	require.NoError(t, m.Reply(ctx, id, messaging.Outgoing{Text: "Try [Lello](geo:41.1469,-8.6115)."}))
	link := "Try [Lello](https://www.openstreetmap.org/?mlat=41.1469&mlon=-8.6115#map=17/41.1469/-8.6115)."
	assert.Equal(t, []string{link, "place Lello, area of 41.1469,-8.6115, 41.1469,-8.6115"}, provider.messages("1")[1:])
	assert.Equal(t, []string{link}, plain.messages("1")[1:])

	_, err = messaging.New(messaging.NewStore(), messaging.WithPlaces(nil))
	assert.ErrorIs(t, err, llm.ErrBadParameter)
}
