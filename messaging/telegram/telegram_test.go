package telegram

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	// The time zones, so they're known where the system has none
	_ "time/tzdata"

	// Packages
	client "github.com/mutablelogic/go-client"
	llm "github.com/mutablelogic/go-llm"
	messaging "github.com/mutablelogic/go-llm/messaging"
	assert "github.com/stretchr/testify/assert"
	require "github.com/stretchr/testify/require"
	attribute "go.opentelemetry.io/otel/attribute"
	codes "go.opentelemetry.io/otel/codes"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	tracetest "go.opentelemetry.io/otel/sdk/trace/tracetest"
)

const token = "123456:SECRET-token"

// bot is a fake Bot API, which has the updates, and keeps what's sent
type bot struct {
	mu      sync.Mutex
	updates []update
	sent    []sendMessageRequest
	venues  []sendVenueRequest
	uploads []uploaded
	paths   []string
	ids     int64
	batch   int            // The most updates it returns at once, or all of them
	edits   []string       // The messages which were changed, or deleted
	limited map[string]int // The methods which are rate limited, and how many more times
}

// limit rate limits the method, the next times it's called, and returns
// whether it was
func (b *bot) limit(w http.ResponseWriter, method string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.limited[method] <= 0 {
		return false
	}
	b.limited[method]--
	w.WriteHeader(http.StatusTooManyRequests)
	_, _ = w.Write([]byte(`{"ok":false,"error_code":429,"description":"Too Many Requests: retry after 1","parameters":{"retry_after":1}}`))
	return true
}

// uploaded is a file which was sent, with the method, and field, it was sent
// with
type uploaded struct {
	method, field, name, content, chatID, caption, parseMode string
}

func (b *bot) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	b.mu.Lock()
	b.paths = append(b.paths, r.URL.Path)
	b.mu.Unlock()

	// A file, which is downloaded by its path, with the token
	if path, ok := strings.CutPrefix(r.URL.Path, "/file/bot"+token+"/"); ok {
		w.Header().Set("Content-Type", "application/octet-stream")
		_, _ = w.Write([]byte("content of " + path))
		return
	}
	method, ok := strings.CutPrefix(r.URL.Path, "/bot"+token+"/")
	w.Header().Set("Content-Type", "application/json")
	if !ok {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"ok":false,"error_code":401,"description":"Unauthorized"}`))
		return
	}
	if b.limit(w, method) {
		return
	}
	switch method {
	case "getMe":
		_ = json.NewEncoder(w).Encode(response[user]{OK: true, Result: user{ID: 1, IsBot: true, FirstName: "Ada", Username: "ada_bot"}})
	case "getUpdates":
		var req getUpdatesRequest
		_ = json.NewDecoder(r.Body).Decode(&req)
		b.mu.Lock()
		var result []update
		for _, u := range b.updates {
			if u.ID >= req.Offset && (b.batch == 0 || len(result) < b.batch) {
				result = append(result, u)
			}
		}
		b.mu.Unlock()
		if len(result) == 0 {
			// Wait, as a long poll does, for a while
			select {
			case <-r.Context().Done():
			case <-time.After(50 * time.Millisecond):
			}
		}
		_ = json.NewEncoder(w).Encode(response[[]update]{OK: true, Result: result})
	case "sendMessage":
		var req sendMessageRequest
		_ = json.NewDecoder(r.Body).Decode(&req)
		if strings.Contains(req.Text, "unparseable") && req.ParseMode == "HTML" {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"ok":false,"error_code":400,"description":"Bad Request: can't parse entities: Unsupported start tag"}`))
			return
		}
		if req.ChatID == "404" {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"ok":false,"error_code":400,"description":"Bad Request: chat not found"}`))
			return
		}
		b.mu.Lock()
		b.sent = append(b.sent, req)
		b.ids++
		id := b.ids
		b.mu.Unlock()
		_ = json.NewEncoder(w).Encode(response[message]{OK: true, Result: message{ID: id}})
	case "sendVenue":
		var req sendVenueRequest
		_ = json.NewDecoder(r.Body).Decode(&req)
		b.mu.Lock()
		b.venues = append(b.venues, req)
		b.ids++
		id := b.ids
		b.mu.Unlock()
		_ = json.NewEncoder(w).Encode(response[message]{OK: true, Result: message{ID: id}})
	case "sendPhoto", "sendVoice", "sendAudio", "sendDocument":
		if err := r.ParseMultipartForm(1 << 20); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		u := uploaded{method: method, chatID: r.FormValue("chat_id"), caption: r.FormValue("caption"), parseMode: r.FormValue("parse_mode")}
		if strings.Contains(u.caption, "unparseable") && u.parseMode == "HTML" {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"ok":false,"error_code":400,"description":"Bad Request: can't parse entities: Unsupported start tag"}`))
			return
		}
		for field, files := range r.MultipartForm.File {
			u.field, u.name = field, files[0].Filename
			f, _ := files[0].Open()
			data, _ := io.ReadAll(f)
			f.Close()
			u.content = string(data)
		}
		b.mu.Lock()
		b.uploads = append(b.uploads, u)
		b.ids++
		id := b.ids
		b.mu.Unlock()
		_ = json.NewEncoder(w).Encode(response[message]{OK: true, Result: message{ID: id}})
	case "editMessageText":
		var req editMessageTextRequest
		_ = json.NewDecoder(r.Body).Decode(&req)
		b.mu.Lock()
		b.edits = append(b.edits, fmt.Sprintf("edit %s %d %s", req.ChatID, req.MessageID, req.Text))
		b.mu.Unlock()
		if req.Text == "same" {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"ok":false,"error_code":400,"description":"Bad Request: message is not modified"}`))
			return
		}
		_ = json.NewEncoder(w).Encode(response[message]{OK: true, Result: message{ID: req.MessageID}})
	case "deleteMessage":
		var req deleteMessageRequest
		_ = json.NewDecoder(r.Body).Decode(&req)
		b.mu.Lock()
		b.edits = append(b.edits, fmt.Sprintf("delete %s %d", req.ChatID, req.MessageID))
		b.mu.Unlock()
		_ = json.NewEncoder(w).Encode(response[bool]{OK: true, Result: true})
	case "getFile":
		var req getFileRequest
		_ = json.NewDecoder(r.Body).Decode(&req)
		_ = json.NewEncoder(w).Encode(response[file]{OK: true, Result: file{FileID: req.FileID, FilePath: "files/" + req.FileID}})
	case "sendChatAction":
		_ = json.NewEncoder(w).Encode(response[bool]{OK: true, Result: true})
	default:
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"ok":false,"error_code":404,"description":"Not Found"}`))
	}
}

func newBot(t *testing.T, b *bot) *Telegram {
	t.Helper()
	server := httptest.NewServer(b)
	t.Cleanup(server.Close)
	tg, err := New(token, WithClientOpts(client.OptEndpoint(server.URL)))
	require.NoError(t, err)
	return tg
}

func Test_Telegram_New(t *testing.T) {
	ctx := context.Background()
	b := &bot{}
	tg := newBot(t, b)

	// Telegram isn't called, until the username is needed, once
	assert.Empty(t, b.paths)
	assert.Empty(t, tg.Username())
	assert.Equal(t, "telegram", tg.Name())
	name, err := tg.Connect(ctx)
	require.NoError(t, err)
	assert.Equal(t, "@ada_bot", name)
	link, err := tg.Link(ctx, "abc-_1")
	require.NoError(t, err)
	assert.Equal(t, "https://t.me/ada_bot?start=abc-_1", link)
	assert.Equal(t, "ada_bot", tg.Username())
	_, err = tg.Link(ctx, "again")
	require.NoError(t, err)
	assert.Equal(t, []string{"/bot" + token + "/getMe"}, b.paths)

	// A wrong token is ErrForbidden, which doesn't have it
	server := httptest.NewServer(b)
	defer server.Close()
	wrong, err := New("999:WRONG", WithClientOpts(client.OptEndpoint(server.URL)))
	require.NoError(t, err)
	_, err = wrong.Link(ctx, "abc")
	require.Error(t, err)
	assert.ErrorIs(t, err, llm.ErrForbidden)
	assert.Contains(t, err.Error(), "Unauthorized")
	assert.NotContains(t, err.Error(), "WRONG")
	err = wrong.Receive(ctx, func(context.Context, messaging.Message) error { return nil })
	assert.ErrorIs(t, err, llm.ErrForbidden)

	_, err = New(" ")
	assert.Error(t, err)
}

func Test_Telegram_RateLimited(t *testing.T) {
	ctx := context.Background()

	// A link, and receiving, aren't tried again, so they say why at once,
	// with how long to wait
	b := &bot{limited: map[string]int{"getMe": 1}}
	tg := newBot(t, b)
	_, err := tg.Link(ctx, "abc")
	var e *Error
	require.ErrorAs(t, err, &e)
	assert.Equal(t, http.StatusTooManyRequests, e.Code)
	assert.Equal(t, "getMe", e.Method)
	assert.Equal(t, time.Second, e.RetryAfter())
	assert.Equal(t, time.Second, messaging.RetryAfter(err))
	assert.ErrorIs(t, err, llm.ErrServiceUnavailable)
	assert.Equal(t, "telegram getMe: Too Many Requests: retry after 1", err.Error())

	// Until it can be, getMe isn't called again, by a link, or receiving,
	// which are told how much longer to wait
	_, err = tg.Link(ctx, "abc")
	require.ErrorAs(t, err, &e)
	assert.Greater(t, e.RetryAfter(), time.Duration(0))
	assert.LessOrEqual(t, e.RetryAfter(), time.Second)
	err = tg.Receive(ctx, func(context.Context, messaging.Message) error { return nil })
	assert.ErrorIs(t, err, llm.ErrServiceUnavailable)
	assert.Len(t, b.paths, 1)

	// Once it can be, it is
	time.Sleep(time.Second)
	link, err := tg.Link(ctx, "abc")
	require.NoError(t, err)
	assert.Equal(t, "https://t.me/ada_bot?start=abc", link)
	assert.Len(t, b.paths, 2)

	// Links at once call getMe once
	b = &bot{}
	tg = newBot(t, b)
	var wg sync.WaitGroup
	for range 5 {
		wg.Go(func() {
			_, err := tg.Link(ctx, "abc")
			assert.NoError(t, err)
		})
	}
	wg.Wait()
	assert.Equal(t, []string{"/bot" + token + "/getMe"}, b.paths)

	b = &bot{limited: map[string]int{"getUpdates": 1}}
	tg = newBot(t, b)
	err = tg.Receive(ctx, func(context.Context, messaging.Message) error { return nil })
	assert.Equal(t, time.Second, messaging.RetryAfter(err))

	// A message, and a file, are sent again, once they can be
	b = &bot{limited: map[string]int{"sendMessage": 1, "sendDocument": 1}}
	tg = newBot(t, b)
	start := time.Now()
	sent, err := tg.Send(ctx, "7", "hello")
	require.NoError(t, err)
	assert.Len(t, sent, 1)
	assert.GreaterOrEqual(t, time.Since(start), time.Second)
	opened := 0
	sent, err = tg.SendFile(ctx, "7", messaging.File{Name: "notes.txt", Type: "text/plain", Size: 5}, func() (io.ReadCloser, error) {
		opened++
		return io.NopCloser(strings.NewReader("notes")), nil
	}, "")
	require.NoError(t, err)
	assert.Len(t, sent, 1)
	assert.Equal(t, 2, opened)
	require.Len(t, b.uploads, 1)
	assert.Equal(t, "notes", b.uploads[0].content)

	// It isn't sent again, more than a few times
	b = &bot{limited: map[string]int{"sendMessage": maxAttempts}}
	tg = newBot(t, b)
	_, err = tg.Send(ctx, "7", "hello")
	assert.ErrorIs(t, err, llm.ErrServiceUnavailable)
	assert.Empty(t, b.sent)

	// Nor after the context is cancelled
	b = &bot{limited: map[string]int{"sendMessage": 1}}
	tg = newBot(t, b)
	cancelled, cancel := context.WithTimeout(ctx, 100*time.Millisecond)
	defer cancel()
	_, err = tg.Send(cancelled, "7", "hello")
	assert.ErrorIs(t, err, llm.ErrServiceUnavailable)
	assert.Empty(t, b.sent)
}

func Test_Telegram_Receive(t *testing.T) {
	b := &bot{updates: []update{
		{ID: 10, Message: &message{ID: 1, From: &user{ID: 7, FirstName: "David", LastName: "T"}, Chat: chat{ID: 7, Type: "private", FirstName: "David", LastName: "T"}, Date: 1700000000, Text: "/start abc"}},
		{ID: 11, Message: &message{ID: 2, From: &user{ID: 8, IsBot: true}, Chat: chat{ID: 8}, Text: "from a bot"}},
		{ID: 12, Message: &message{ID: 3, From: &user{ID: 7, FirstName: "David"}, Chat: chat{ID: -100, Type: "group", Title: "Family"}, Text: "hello"}},
		{ID: 13},
	}}
	tg := newBot(t, b)

	ctx, cancel := context.WithCancel(context.Background())
	var got []messaging.Message
	err := tg.Receive(ctx, func(_ context.Context, m messaging.Message) error {
		got = append(got, m)
		if len(got) == 2 {
			cancel()
		}
		return nil
	})
	require.NoError(t, err)
	require.Len(t, got, 2)
	assert.Equal(t, messaging.Message{Address: "7", Title: "David T", From: "David T", Code: "abc", Text: "/start abc", Time: time.Unix(1700000000, 0).UTC()}, got[0])
	assert.Equal(t, "-100", got[1].Address)
	assert.Equal(t, "Family", got[1].Title)
	assert.Empty(t, got[1].Code)
	assert.Equal(t, int64(14), tg.offset)
}

func Test_Telegram_Send(t *testing.T) {
	b := &bot{}
	tg := newBot(t, b)
	ctx := context.Background()

	_, err := tg.Send(ctx, "7", "Hello **David**")
	require.NoError(t, err)
	require.NoError(t, tg.Typing(ctx, "7"))
	assert.Equal(t, sendMessageRequest{ChatID: "7", Text: "Hello <b>David</b>", ParseMode: "HTML", LinkPreviewOptions: &linkPreviewOptions{IsDisabled: true}}, b.sent[0])

	// A long reply is in parts, between paragraphs
	long := strings.Repeat("word ", 700) + "\n\n" + strings.Repeat("more ", 700)
	sent, err := tg.Send(ctx, "7", long)
	require.NoError(t, err)
	require.Len(t, sent, 2, "a message for each part")
	assert.True(t, sent[0].Text)
	assert.NotEqual(t, sent[0].ID, sent[1].ID)
	require.Len(t, b.sent, 3)
	assert.Equal(t, strings.TrimSpace(strings.Repeat("word ", 700)), b.sent[1].Text)
	assert.Equal(t, strings.TrimSpace(strings.Repeat("more ", 700)), b.sent[2].Text)

	// HTML which Telegram can't parse is sent as plain text
	b.mu.Lock()
	b.sent = nil
	b.mu.Unlock()
	_, err = tg.Send(ctx, "7", "**Bold** <unparseable>")
	require.NoError(t, err)
	require.Len(t, b.sent, 1)
	assert.Equal(t, "Bold <unparseable>", b.sent[0].Text)
	assert.Empty(t, b.sent[0].ParseMode)

	_, err = tg.Send(ctx, "404", "Hello")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "chat not found")
	assert.NotContains(t, err.Error(), "SECRET")
}

func Test_Telegram_StartCode(t *testing.T) {
	for text, want := range map[string]string{
		"/start abc":         "abc",
		"/start@ada_bot abc": "abc",
		"/start":             "",
		"/stop abc":          "",
		"hello":              "",
		"/start a b":         "",
	} {
		assert.Equal(t, want, startCode(text), text)
	}
}

func Test_Telegram_Split(t *testing.T) {
	assert.Equal(t, []string{"short"}, split("short", 10))
	assert.Equal(t, []string{"one two", "three"}, split("one two three", 10))
	assert.Equal(t, []string{"para one.", "para two"}, split("para one.\n\npara two", 15))
	assert.Equal(t, []string{"abcdefghij", "klm"}, split("abcdefghijklm", 10))
	assert.Equal(t, []string{"ééééé", "ééé"}, split("éééééééé", 5))
	assert.Empty(t, split("  ", 10))
}

func Test_Telegram_RedirectError(t *testing.T) {
	// A redirect with a Location which isn't valid is an error, which hasn't
	// the token
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Location", "http://[::1]:namedport")
		w.WriteHeader(http.StatusFound)
	}))
	defer server.Close()
	tg, err := New(token, WithClientOpts(client.OptEndpoint(server.URL)))
	require.NoError(t, err)
	_, err = tg.Link(context.Background(), "abc")
	require.Error(t, err)
	assert.NotContains(t, err.Error(), "SECRET")
}

func Test_Telegram_SendFile(t *testing.T) {
	b := &bot{}
	tg := newBot(t, b)
	ctx := context.Background()
	opened := 0
	file := func(name, mimeType, content string) (messaging.File, func() (io.ReadCloser, error)) {
		return messaging.File{URI: "resource:///x", Name: name, Type: mimeType, Size: int64(len(content))}, func() (io.ReadCloser, error) {
			opened++
			return io.NopCloser(strings.NewReader(content)), nil
		}
	}

	// An image is a photo, with its caption, formatted
	f, r := file("chart.png", "image/png", "PNG")
	sent, err := tg.SendFile(ctx, "7", f, r, "The **weather**")
	require.NoError(t, err)
	assert.Equal(t, []messaging.Sent{{ID: "1", File: "chart.png", Caption: true}}, sent)
	// Ogg is a voice message, MP3 a track, and WAV a document
	f, r = file("speech.ogg", "audio/ogg", "OGG")
	_, err = tg.SendFile(ctx, "7", f, r, "Here's the *weather*")
	require.NoError(t, err)
	f, r = file("speech.mp3", "audio/mpeg", "MP3")
	_, err = tg.SendFile(ctx, "7", f, r, "")
	require.NoError(t, err)
	f, r = file("", "audio/wav", "RIFF")
	_, err = tg.SendFile(ctx, "7", f, r, "")
	require.NoError(t, err)
	require.Len(t, b.uploads, 4)
	assert.Equal(t, uploaded{method: "sendPhoto", field: "photo", name: "chart.png", content: "PNG", chatID: "7", caption: "The <b>weather</b>", parseMode: "HTML"}, b.uploads[0])
	assert.Equal(t, uploaded{method: "sendVoice", field: "voice", name: "speech.ogg", content: "OGG", chatID: "7", caption: "Here's the <i>weather</i>", parseMode: "HTML"}, b.uploads[1], "a voice message, with its caption")
	assert.Equal(t, uploaded{method: "sendAudio", field: "audio", name: "speech.mp3", content: "MP3", chatID: "7"}, b.uploads[2])
	assert.Equal(t, "sendDocument", b.uploads[3].method)
	assert.Equal(t, "document", b.uploads[3].field)
	assert.Equal(t, "file.wav", b.uploads[3].name)
	assert.Empty(t, b.sent)

	// A caption which is too long is a message before it
	long := strings.Repeat("word ", 300)
	f, r = file("chart.png", "image/png", "PNG")
	sent, err = tg.SendFile(ctx, "7", f, r, long)
	require.NoError(t, err)
	assert.Equal(t, []messaging.Sent{{ID: "5", Text: true}, {ID: "6", File: "chart.png"}}, sent, "the caption, and then the file, without it")
	require.Len(t, b.sent, 1)
	assert.Equal(t, strings.TrimSpace(long), b.sent[0].Text)
	assert.Empty(t, b.uploads[4].caption)

	// A file which is too large is a note, after its caption, which isn't
	// lost, and it isn't opened
	opened = 0
	f = messaging.File{Name: "photo.png", Type: "image/png", Size: 60 << 20}
	sent, err = tg.SendFile(ctx, "7", f, func() (io.ReadCloser, error) {
		opened++
		return io.NopCloser(strings.NewReader("")), nil
	}, "A big photo")
	require.NoError(t, err)
	assert.Equal(t, []messaging.Sent{{ID: "7", Text: true}, {ID: "8", File: "photo.png", Note: "too large to send: it's 60.0 MiB, more than the 50.0 MiB a Telegram bot can send, so this is a note in its place; link to it in your reply instead"}}, sent)
	assert.Len(t, b.uploads, 5)
	assert.Zero(t, opened)
	assert.Equal(t, "A big photo", b.sent[1].Text)
	assert.Equal(t, "📎 photo.png is too large to send here (60.0 MiB, more than the 50.0 MiB a bot can send)", b.sent[2].Text)

	// A caption whose formatting Telegram can't parse is sent as plain
	// text, with the file, opened again
	opened = 0
	f, r = file("chart.png", "image/png", "PNG")
	sent, err = tg.SendFile(ctx, "7", f, r, "**unparseable** chart")
	require.NoError(t, err)
	assert.Equal(t, []messaging.Sent{{ID: "9", File: "chart.png", Caption: true}}, sent)
	assert.Equal(t, 2, opened)
	require.Len(t, b.uploads, 6)
	assert.Equal(t, uploaded{method: "sendPhoto", field: "photo", name: "chart.png", content: "PNG", chatID: "7", caption: "unparseable chart"}, b.uploads[5])
}

func Test_Telegram_Kind(t *testing.T) {
	for _, c := range []struct {
		mimeType string
		size     int64
		want     string
	}{
		{"image/jpeg", 100, "photo"},
		{"image/png; charset=binary", 100, "photo"},
		{"image/png", 11 << 20, "document"},
		{"image/gif", 100, "document"},
		{"audio/ogg", 100, "voice"},
		{"audio/mpeg", 100, "audio"},
		{"audio/x-m4a", 100, "audio"},
		{"audio/wav", 100, "document"},
		{"text/markdown", 100, "document"},
		{"", 100, "document"},
	} {
		assert.Equal(t, c.want, kind(messaging.File{Type: c.mimeType, Size: c.size}), c.mimeType)
	}
}

func Test_Telegram_Attachments(t *testing.T) {
	// Sent at 10:35, UTC, which is 11:35 in Berlin
	sent := time.Date(2026, 11, 8, 10, 35, 12, 0, time.UTC).Unix()
	david := &user{ID: 7, FirstName: "David"}
	here := chat{ID: 7, Type: "private", FirstName: "David"}
	b := &bot{updates: []update{
		// A photo, in its sizes, with a caption
		{ID: 1, Message: &message{Date: sent, ID: 1, From: david, Chat: here, Caption: "What's this?", Photo: []photoSize{
			{FileID: "small", FileUniqueID: "u1", Width: 90, Height: 60, FileSize: 1000},
			{FileID: "large", FileUniqueID: "u2", Width: 1280, Height: 853, FileSize: 90000},
			{FileID: "medium", FileUniqueID: "u3", Width: 320, Height: 213, FileSize: 9000},
		}}},
		// A voice message, without text
		{ID: 2, Message: &message{Date: sent, ID: 2, From: david, Chat: here, Voice: &media{FileID: "voice", FileUniqueID: "v1", MimeType: "audio/ogg", FileSize: 5000, Duration: 65}}},
		// An album of two photos, whose caption is on the second
		{ID: 3, Message: &message{Date: sent, ID: 3, From: david, Chat: here, MediaGroupID: "album", Photo: []photoSize{{FileID: "a1", FileUniqueID: "a1", Width: 100, Height: 100}}}},
		{ID: 4, Message: &message{Date: sent, ID: 4, From: david, Chat: here, MediaGroupID: "album", Caption: "Our trip", Photo: []photoSize{{FileID: "a2", FileUniqueID: "a2", Width: 100, Height: 100}}}},
		// A video which is too large, a document, with its name, and one
		// whose type Telegram doesn't know
		{ID: 5, Message: &message{Date: sent, ID: 5, From: david, Chat: here, Video: &media{FileID: "film", FileUniqueID: "f1", FileName: "film.mp4", MimeType: "video/mp4", FileSize: 25 << 20}}},
		{ID: 6, Message: &message{Date: sent, ID: 6, From: david, Chat: here, Document: &media{FileID: "doc", FileUniqueID: "d1", FileName: "report.pdf", MimeType: "application/pdf", FileSize: 3000}}},
		{ID: 7, Message: &message{Date: sent, ID: 7, From: david, Chat: here, Document: &media{FileID: "notes", FileUniqueID: "n1", FileName: "notes.md", MimeType: "application/octet-stream", FileSize: 30}}},
	}}
	tg := newBot(t, b)
	berlin, err := time.LoadLocation("Europe/Berlin")
	require.NoError(t, err, "as time/tzdata is embedded")
	tg.SetLocation(func() *time.Location { return berlin })

	ctx, cancel := context.WithCancel(context.Background())
	var got []messaging.Message
	require.NoError(t, tg.Receive(ctx, func(_ context.Context, m messaging.Message) error {
		got = append(got, m)
		if len(got) == 6 {
			cancel()
		}
		return nil
	}))
	require.Len(t, got, 6, "the album is one message")
	names := func(m messaging.Message) []string {
		var result []string
		for _, a := range m.Attachments {
			result = append(result, a.Name+" "+a.Type)
		}
		return result
	}

	// The photo is its largest size, with its caption as the text, and
	// says it was compressed
	assert.Equal(t, "What's this?", got[0].Text)
	assert.Equal(t, []string{"photo-2026-11-08-1135.jpg image/jpeg"}, names(got[0]), "named after when it was sent, in the person's time zone")
	assert.Equal(t, int64(90000), got[0].Attachments[0].Size)
	assert.True(t, got[0].Caption, "the text is the caption")
	assert.Equal(t, "What's this? A photo, which Telegram compressed, so small text in it can be hard to read; sent as a file, rather than a photo, it's full size, Telegram file u2", got[0].Attachments[0].Description)

	// The voice message is Ogg, without text, or a caption, and says how
	// long it is
	assert.Empty(t, got[1].Text)
	assert.False(t, got[1].Caption)
	assert.Equal(t, []string{"voice-note-2026-11-08-1135.ogg audio/ogg"}, names(got[1]))
	assert.Equal(t, "A voice message, 1 minute 5 seconds long, Telegram file v1", got[1].Attachments[0].Description)

	// The album's photos are one message, with its caption, which is each
	// photo's
	assert.Equal(t, "Our trip", got[2].Text)
	assert.True(t, got[2].Caption)
	for _, a := range got[2].Attachments {
		assert.True(t, strings.HasPrefix(a.Description, "Our trip. A photo"), a.Description)
	}
	assert.Equal(t, []string{"photo-2026-11-08-1135-1.jpg image/jpeg", "photo-2026-11-08-1135-2.jpg image/jpeg"}, names(got[2]), "numbered, as there's more than one")

	// The video, which is too large to download, is unavailable, saying
	// why, and nothing is sent to the chat, as it may not be connected
	require.Len(t, got[3].Attachments, 1)
	assert.Nil(t, got[3].Attachments[0].Open)
	assert.Contains(t, got[3].Attachments[0].Unavailable, "too large (25.0 MiB)")
	assert.Empty(t, b.sent)

	// The document keeps its name, and type, and one whose type Telegram
	// doesn't know has none, so it's detected
	assert.Equal(t, []string{"report.pdf application/pdf"}, names(got[4]))
	assert.Equal(t, []string{"notes.md "}, names(got[5]))

	// A file is downloaded as it's read, by its path, with the token
	content, err := got[0].Attachments[0].Open(context.Background())
	require.NoError(t, err)
	data, err := io.ReadAll(content)
	require.NoError(t, err)
	require.NoError(t, content.Close())
	assert.Equal(t, "content of files/large", string(data))
	assert.Contains(t, b.paths, "/file/bot"+token+"/files/large")
}

func Test_Telegram_AlbumBetweenPolls(t *testing.T) {
	david := &user{ID: 7, FirstName: "David"}
	here := chat{ID: 7, Type: "private", FirstName: "David"}

	// An album, whose messages come a poll at a time, and then text
	b := &bot{batch: 1, updates: []update{
		{ID: 1, Message: &message{ID: 1, From: david, Chat: here, MediaGroupID: "receipt", Photo: []photoSize{{FileID: "p1", FileUniqueID: "p1", Width: 10, Height: 10}}}},
		{ID: 2, Message: &message{ID: 2, From: david, Chat: here, MediaGroupID: "receipt", Caption: "My receipt", Photo: []photoSize{{FileID: "p2", FileUniqueID: "p2", Width: 10, Height: 10}}}},
		{ID: 3, Message: &message{ID: 3, From: david, Chat: here, MediaGroupID: "receipt", Photo: []photoSize{{FileID: "p3", FileUniqueID: "p3", Width: 10, Height: 10}}}},
		{ID: 4, Message: &message{ID: 4, From: david, Chat: here, Text: "Thanks"}},
	}}
	tg := newBot(t, b)
	ctx, cancel := context.WithCancel(context.Background())
	var got []messaging.Message
	require.NoError(t, tg.Receive(ctx, func(_ context.Context, m messaging.Message) error {
		got = append(got, m)
		if len(got) == 2 {
			cancel()
		}
		return nil
	}))
	require.Len(t, got, 2)
	assert.Equal(t, "My receipt", got[0].Text)
	assert.Len(t, got[0].Attachments, 3, "the album is one message, though it came in three polls")
	assert.Equal(t, "Thanks", got[1].Text)
}

func Test_Telegram_Duration(t *testing.T) {
	for seconds, want := range map[int]string{1: "1 second", 9: "9 seconds", 60: "1 minute", 61: "1 minute 1 second", 125: "2 minutes 5 seconds", 3600: "60 minutes"} {
		assert.Equal(t, want, duration(seconds))
	}
}

func Test_Telegram_EditDelete(t *testing.T) {
	b := &bot{}
	tg := newBot(t, b)
	ctx := context.Background()

	// A message is changed, as it is, and changing it to the same text
	// isn't an error, and it's deleted
	require.NoError(t, tg.Edit(ctx, "7", "42", "⏳ Speaking the text aloud"))
	require.NoError(t, tg.Edit(ctx, "7", "42", "same"))
	require.NoError(t, tg.Delete(ctx, "7", "42"))
	assert.Equal(t, []string{"edit 7 42 ⏳ Speaking the text aloud", "edit 7 42 same", "delete 7 42"}, b.edits)
	assert.ErrorIs(t, tg.Edit(ctx, "7", "x", "text"), llm.ErrBadParameter)
	assert.ErrorIs(t, tg.Delete(ctx, "7", "x"), llm.ErrBadParameter)
}

func Test_Telegram_DownloadClosed(t *testing.T) {
	// A file which is closed before it's all read stops being downloaded,
	// as its request is cancelled
	cancelled := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasSuffix(r.URL.Path, "/getMe"):
			_ = json.NewEncoder(w).Encode(response[user]{OK: true, Result: user{Username: "ada_bot"}})
		case strings.HasSuffix(r.URL.Path, "/getFile"):
			_ = json.NewEncoder(w).Encode(response[file]{OK: true, Result: file{FilePath: "files/big"}})
		default:
			w.Header().Set("Content-Type", "application/octet-stream")
			_, _ = w.Write([]byte("start"))
			w.(http.Flusher).Flush()
			select {
			case <-r.Context().Done():
				close(cancelled)
			case <-time.After(3 * time.Second):
				// It wasn't cancelled, which the test says
			}
		}
	}))
	defer server.Close()
	tg, err := New(token, WithClientOpts(client.OptEndpoint(server.URL)))
	require.NoError(t, err)
	content, err := tg.opener("big")(context.Background())
	require.NoError(t, err)
	start := make([]byte, 5)
	_, err = io.ReadFull(content, start)
	require.NoError(t, err)
	assert.Equal(t, "start", string(start))
	require.NoError(t, content.Close())
	select {
	case <-cancelled:
	case <-time.After(2 * time.Second):
		t.Fatal("the download wasn't cancelled when it was closed")
	}
}

func Test_Telegram_Tracing(t *testing.T) {
	ctx := context.Background()
	recorder := tracetest.NewSpanRecorder()
	tracer := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(recorder)).Tracer("test")
	server := httptest.NewServer(&bot{limited: map[string]int{"sendMessage": 1}})
	defer server.Close()
	tg, err := New(token, WithTracer(tracer), WithClientOpts(client.OptEndpoint(server.URL)))
	require.NoError(t, err)

	// A message, which is rate limited, is one span, which says it waited
	_, err = tg.Send(ctx, "7", "hello")
	require.NoError(t, err)
	spans := recorder.Ended()
	require.Len(t, spans, 1)
	assert.Equal(t, "telegram.Send", spans[0].Name())
	assert.Contains(t, spans[0].Attributes(), attribute.String("arg.address", "7"))
	require.Len(t, spans[0].Events(), 1)
	assert.Equal(t, "rate limited", spans[0].Events()[0].Name)
	assert.Contains(t, spans[0].Events()[0].Attributes, attribute.String("retry_after", "1s"))

	// A link, whose error is the span's
	wrong, err := New("999:WRONG", WithTracer(tracer), WithClientOpts(client.OptEndpoint(server.URL)))
	require.NoError(t, err)
	_, err = wrong.Link(ctx, "abc")
	require.Error(t, err)
	spans = recorder.Ended()
	require.Len(t, spans, 2)
	assert.Equal(t, "telegram.Link", spans[1].Name())
	assert.Equal(t, codes.Error, spans[1].Status().Code)
	assert.NotContains(t, spans[1].Status().Description, "WRONG")
}

func Test_Telegram_ErrorKinds(t *testing.T) {
	for code, kind := range map[int]error{
		http.StatusBadRequest:          llm.ErrBadParameter,
		http.StatusUnauthorized:        llm.ErrForbidden,
		http.StatusForbidden:           llm.ErrForbidden,
		http.StatusNotFound:            llm.ErrNotFound,
		http.StatusConflict:            llm.ErrConflict,
		http.StatusTooManyRequests:     llm.ErrServiceUnavailable,
		http.StatusInternalServerError: llm.ErrServiceUnavailable,
		http.StatusBadGateway:          llm.ErrServiceUnavailable,
		599:                            llm.ErrServiceUnavailable,
		http.StatusTeapot:              llm.ErrInternalServerError,
	} {
		assert.ErrorIs(t, &Error{Method: "getMe", Code: code}, kind, code)
	}
}

func Test_Telegram_LookupCancelled(t *testing.T) {
	// A link, which waits for getMe, which another is calling, stops
	// waiting once its context is cancelled
	release := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		<-release
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(response[user]{OK: true, Result: user{ID: 1, IsBot: true, Username: "ada_bot"}})
	}))
	defer server.Close()
	defer close(release)
	tg, err := New(token, WithClientOpts(client.OptEndpoint(server.URL)))
	require.NoError(t, err)
	go func() { _, _ = tg.Connect(context.Background()) }()
	require.Eventually(t, func() bool { return len(tg.lookup) == 1 }, time.Second, 5*time.Millisecond)

	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, err = tg.Link(ctx, "abc")
	assert.ErrorIs(t, err, context.DeadlineExceeded)
	assert.Less(t, time.Since(start), time.Second)
}

func Test_Telegram_Positions(t *testing.T) {
	// A location, and a place, shared with the bot, are where the person
	// is, and one in a group isn't, as it isn't one person's, so the
	// group's message, which has nothing else, isn't received
	sent := time.Date(2026, 12, 14, 15, 0, 0, 0, time.UTC).Unix()
	david := &user{ID: 7, FirstName: "David"}
	here := chat{ID: 7, Type: "private", FirstName: "David"}
	group := chat{ID: -100, Type: "group", Title: "Friends"}
	b := &bot{updates: []update{
		{ID: 1, Message: &message{Date: sent, ID: 1, From: david, Chat: group, Location: &location{Latitude: 52.52, Longitude: 13.405}}},
		{ID: 2, Message: &message{Date: sent, ID: 2, From: david, Chat: here, Location: &location{Latitude: 38.7114, Longitude: -9.13, LivePeriod: 900}}},
		{ID: 3, Message: &message{Date: sent, ID: 3, From: david, Chat: here, Venue: &venue{Location: location{Latitude: 41.15, Longitude: -8.61}, Title: "Livraria Lello", Address: "Porto"}}},
	}}
	tg := newBot(t, b)

	ctx, cancel := context.WithCancel(context.Background())
	var got []messaging.Message
	require.NoError(t, tg.Receive(ctx, func(_ context.Context, m messaging.Message) error {
		got = append(got, m)
		if len(got) == 2 {
			cancel()
		}
		return nil
	}))
	require.Len(t, got, 2)
	assert.Equal(t, &messaging.Position{Lat: 38.7114, Lon: -9.13}, got[0].Position)
	assert.Empty(t, got[0].Text)
	assert.Equal(t, &messaging.Position{Lat: 41.15, Lon: -8.61}, got[1].Position)
}

func Test_Telegram_SendPlace(t *testing.T) {
	// A place is a venue, with its name, and address, or its coordinates,
	// when it has none
	b := &bot{}
	tg := newBot(t, b)
	sent, err := tg.SendPlace(context.Background(), "7", messaging.Place{Name: "Livraria Lello", Lat: 41.1469, Lon: -8.6115, Address: "Vitória, Porto, Portugal"})
	require.NoError(t, err)
	require.Len(t, sent, 1)
	_, err = tg.SendPlace(context.Background(), "7", messaging.Place{Name: "Here", Lat: 52.52, Lon: 13.4})
	require.NoError(t, err)
	assert.Equal(t, []sendVenueRequest{
		{ChatID: "7", Latitude: 41.1469, Longitude: -8.6115, Title: "Livraria Lello", Address: "Vitória, Porto, Portugal"},
		{ChatID: "7", Latitude: 52.52, Longitude: 13.4, Title: "Here", Address: "52.52, 13.4"},
	}, b.venues)
}
