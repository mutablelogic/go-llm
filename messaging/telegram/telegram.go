// Package telegram is the Telegram messaging provider, a bot, whose chats
// are channels. It receives messages by long polling, so the server needs
// no address on the internet.
package telegram

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	// Packages
	client "github.com/mutablelogic/go-client"
	otel "github.com/mutablelogic/go-client/pkg/otel"
	llm "github.com/mutablelogic/go-llm"
	messaging "github.com/mutablelogic/go-llm/messaging"
	types "github.com/mutablelogic/go-server/pkg/types"
	attribute "go.opentelemetry.io/otel/attribute"
	trace "go.opentelemetry.io/otel/trace"
)

///////////////////////////////////////////////////////////////////////////////
// TYPES

// Telegram is a Telegram bot, whose chats are channels
type Telegram struct {
	client *client.Client
	tracer trace.Tracer
	zone   func() *time.Location

	// The bot's username, once it's known, and, while getMe is rate
	// limited, its error, and until when, which Receive, and Link, share,
	// so neither calls it again before then. lookup is held while it's
	// called, so it's called once at a time, which what's waiting for it
	// can stop waiting for, when its context is cancelled.
	lookup   chan struct{}
	mu       sync.Mutex
	username string
	limited  *Error
	until    time.Time

	// The identifier of the next update, which only Receive changes
	offset int64
}

var _ messaging.Provider = (*Telegram)(nil)
var _ messaging.Typer = (*Telegram)(nil)
var _ messaging.FileSender = (*Telegram)(nil)
var _ messaging.PlaceSender = (*Telegram)(nil)
var _ messaging.Editor = (*Telegram)(nil)
var _ messaging.Connector = (*Telegram)(nil)

///////////////////////////////////////////////////////////////////////////////
// GLOBALS

const (
	// Name is the provider's name
	Name = "telegram"

	// pollTimeout is how long, in seconds, a request for updates waits for
	// one, before it returns none, and albumWait how long it waits for the
	// rest of an album, whose messages were split between requests
	pollTimeout = 30
	albumWait   = 1

	// maxCaption is the most characters of a file's caption, which is less
	// than Telegram's 1,024, as it counts some characters, such as emoji,
	// as two
	maxCaption = 1000

	// maxUpload is the largest file a bot can send, and maxPhoto the
	// largest image which is sent as a photo, rather than a document, and
	// maxDownload the largest file a bot can download
	maxUpload   = 50 << 20
	maxPhoto    = 10 << 20
	maxDownload = 20 << 20

	// maxText is the most characters of a message, beyond which a text is
	// sent as more than one, which is less than Telegram's 4,096, as it
	// counts some characters, such as emoji, as two
	maxText = 4000
)

///////////////////////////////////////////////////////////////////////////////
// LIFECYCLE

// New returns the bot with the token, from BotFather, with the options,
// such as its tracer, and the client options, such as the user agent, or
// an endpoint for tests. It doesn't
// call Telegram: the token is checked, and the bot's username, which its
// links have, is read, once it receives messages, or makes a link, so a bot
// which Telegram can't be reached for yet, such as while it's rate limited,
// is still added, and is reached later.
func New(token string, opts ...Opt) (*Telegram, error) {
	var o opt
	if err := o.apply(opts); err != nil {
		return nil, err
	}
	c, err := newClient(token, o.clientopts...)
	if err != nil {
		return nil, err
	}
	return &Telegram{client: c, tracer: o.tracer, lookup: make(chan struct{}, 1)}, nil
}

///////////////////////////////////////////////////////////////////////////////
// PUBLIC METHODS

// Name returns the provider's name, telegram
func (*Telegram) Name() string {
	return Name
}

// Username returns the bot's username, once it's known, or empty
func (t *Telegram) Username() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.username
}

// Connect checks the token, reading the bot's username, when it isn't known
// yet, and returns it, such as @ada_bot
func (t *Telegram) Connect(ctx context.Context) (_ string, err error) {
	ctx, endSpan := otel.StartSpan(t.tracer, ctx, "telegram.Connect")
	defer func() { endSpan(err) }()

	username, err := t.me(ctx)
	if err != nil {
		return "", err
	}
	return "@" + username, nil
}

// Link returns the link which opens a chat with the bot, whose Start
// button sends it the code, or why it can't, such as that Telegram can't
// be reached, or the token isn't a bot's, when its username isn't known
func (t *Telegram) Link(ctx context.Context, code string) (_ string, err error) {
	ctx, endSpan := otel.StartSpan(t.tracer, ctx, "telegram.Link")
	defer func() { endSpan(err) }()

	username, err := t.me(ctx)
	if err != nil {
		return "", err
	}
	return "https://t.me/" + url.PathEscape(username) + "?start=" + url.QueryEscape(code), nil
}

// me returns the bot's username, reading it, and so checking the token,
// when it isn't known yet, once at a time. It isn't read again, when it's
// rate limited, until it can be, so what's waiting for it, such as a link,
// is told why at once, with how much longer to wait.
func (t *Telegram) me(ctx context.Context) (string, error) {
	select {
	case t.lookup <- struct{}{}:
		defer func() { <-t.lookup }()
	case <-ctx.Done():
		return "", ctx.Err()
	}
	if err := ctx.Err(); err != nil {
		return "", err
	} else if username, err := t.known(); username != "" || err != nil {
		return username, err
	}
	me, err := callOnce[user](ctx, t.client, "getMe", struct{}{})
	t.mu.Lock()
	defer t.mu.Unlock()
	var e *Error
	if errors.As(err, &e) && e.Retry > 0 {
		t.limited, t.until = e, time.Now().Add(e.Retry)
	}
	if err != nil {
		return "", err
	}
	t.username, t.limited = me.Username, nil
	return t.username, nil
}

// known returns the bot's username, when it's known, or the error of getMe,
// with how much longer to wait, while it's rate limited, or neither
func (t *Telegram) known() (string, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.username != "" {
		return t.username, nil
	} else if t.limited == nil {
		return "", nil
	}
	remaining := time.Until(t.until)
	if remaining <= 0 {
		t.limited = nil
		return "", nil
	}
	e := *t.limited
	e.Retry = remaining
	return "", &e
}

// Receive calls the function with each message people send the bot, until
// the context is cancelled, when it returns nil, or updates can't be read.
// Messages from bots, and without text, are skipped. A message is received
// once, whatever the function returns.
func (t *Telegram) Receive(ctx context.Context, fn func(context.Context, messaging.Message) error) error {
	// The token is checked, and the bot's username read, first
	if _, err := t.me(ctx); err != nil {
		return err
	}

	// An album, whose messages, which are updates of their own, can be
	// split between polls, is held, when it's the last of a poll, until the
	// next, which waits for its other messages briefly
	var held []*message
	deliver := func(group []*message) {
		if m, ok := t.toMessage(ctx, group); ok {
			_ = fn(ctx, m)
		}
	}
	for {
		timeout := pollTimeout
		if held != nil {
			timeout = albumWait
		}
		pollCtx, cancel := context.WithTimeout(ctx, time.Duration(timeout+15)*time.Second)
		updates, err := callOnce[[]update](pollCtx, t.client, "getUpdates", getUpdatesRequest{
			Offset:         t.offset,
			Timeout:        timeout,
			AllowedUpdates: []string{"message"},
		}, client.OptNoTimeout())
		cancel()
		if ctx.Err() != nil {
			return nil
		} else if err != nil {
			if held != nil {
				deliver(held)
			}
			return err
		}

		// The messages of an album, which follow each other, are one
		// message, with all their photos, and videos
		groups := [][]*message{}
		if held != nil {
			groups, held = append(groups, held), nil
		}
		for _, u := range updates {
			t.offset = max(t.offset, u.ID+1)
			if u.Message == nil {
				continue
			} else if n := len(groups); n > 0 && sameAlbum(groups[n-1][0], u.Message) {
				groups[n-1] = append(groups[n-1], u.Message)
				continue
			}
			groups = append(groups, []*message{u.Message})
		}

		// The last, when it's an album, and there were updates, is held, for
		// more of its messages, and the others are delivered
		if n := len(groups); n > 0 && len(updates) > 0 && groups[n-1][0].MediaGroupID != "" {
			held, groups = groups[n-1], groups[:n-1]
		}
		for _, group := range groups {
			deliver(group)
		}
	}
}

// sameAlbum returns whether the message is in the album the other is, in
// the same chat
func sameAlbum(album, m *message) bool {
	return album.MediaGroupID != "" && album.MediaGroupID == m.MediaGroupID && album.Chat.ID == m.Chat.ID
}

// Send sends the text, which is Markdown, to the chat, formatted as
// Telegram's HTML, as more than one message, when it's longer than one can
// be, broken between paragraphs, or other blocks, and as plain text, when
// Telegram can't parse its HTML, and returns the messages it was sent as.
// Links don't have previews.
func (t *Telegram) Send(ctx context.Context, address, text string) (_ []messaging.Sent, err error) {
	ctx, endSpan := otel.StartSpan(t.tracer, ctx, "telegram.Send",
		attribute.String("arg.address", address),
		attribute.Int("arg.text", len(text)),
	)
	defer func() { endSpan(err) }()

	var result []messaging.Sent
	for _, p := range parts(text, maxText) {
		req := sendMessageRequest{ChatID: address, Text: p.html, ParseMode: "HTML", LinkPreviewOptions: &linkPreviewOptions{IsDisabled: true}}
		sent, err := call[message](ctx, t.client, "sendMessage", req)
		if err != nil && strings.Contains(err.Error(), "can't parse entities") {
			req.Text, req.ParseMode = p.plain, ""
			sent, err = call[message](ctx, t.client, "sendMessage", req)
		}
		if err != nil {
			return result, err
		}
		result = append(result, messaging.Sent{ID: messageID(sent), Text: true})
	}
	return result, nil
}

// SendPlace sends the place to the chat, as a venue, which it shows on a
// map, with its name, and address, which is its coordinates, when it has
// none, as a venue has to have one, and returns the message it was sent as
func (t *Telegram) SendPlace(ctx context.Context, address string, place messaging.Place) (_ []messaging.Sent, err error) {
	ctx, endSpan := otel.StartSpan(t.tracer, ctx, "telegram.SendPlace",
		attribute.String("arg.address", address),
	)
	defer func() { endSpan(err) }()

	title := strings.TrimSpace(place.Name)
	where := strings.TrimSpace(place.Address)
	coordinates := strconv.FormatFloat(place.Lat, 'f', -1, 64) + ", " + strconv.FormatFloat(place.Lon, 'f', -1, 64)
	if where == "" {
		where = coordinates
	}
	if title == "" {
		title = where
	}
	sent, err := call[message](ctx, t.client, "sendVenue", sendVenueRequest{ChatID: address, Latitude: place.Lat, Longitude: place.Lon, Title: title, Address: where})
	if err != nil {
		return nil, err
	}
	return []messaging.Sent{{ID: messageID(sent)}}, nil
}

// SendFile sends the file to the chat, as a photo, when it's an image
// Telegram shows as one, a voice message, when it's Ogg, or Opus, audio,
// a track, when it's MP3, or M4A, audio, and otherwise as a document, with
// the caption, which is Markdown, under it, formatted, when it fits, or as
// a message before it, when it doesn't, and returns the messages it was
// sent as. A caption whose formatting Telegram can't parse is sent as plain
// text, with the file again. A file which is larger than a bot can send is
// a note, with its name, after its caption.
func (t *Telegram) SendFile(ctx context.Context, address string, file messaging.File, open func() (io.ReadCloser, error), caption string) (_ []messaging.Sent, err error) {
	ctx, endSpan := otel.StartSpan(t.tracer, ctx, "telegram.SendFile",
		attribute.String("arg.address", address),
		attribute.String("arg.file", file.Name),
		attribute.String("arg.type", file.Type),
		attribute.Int64("arg.size", file.Size),
		attribute.Int("arg.caption", len(caption)),
	)
	defer func() { endSpan(err) }()

	name := fileName(file)
	caption = strings.TrimSpace(caption)
	var result []messaging.Sent
	if file.Size > maxUpload {
		if caption != "" {
			sent, err := t.Send(ctx, address, caption)
			if result = append(result, sent...); err != nil {
				return result, err
			}
		}
		note, err := call[message](ctx, t.client, "sendMessage", sendMessageRequest{ChatID: address, Text: fmt.Sprintf("📎 %s is too large to send here (%s, more than the %s a bot can send)", name, megabytes(file.Size), megabytes(maxUpload))})
		if err != nil {
			return result, err
		}
		return append(result, messaging.Sent{ID: messageID(note), File: name, Note: fmt.Sprintf("too large to send: it's %s, more than the %s a Telegram bot can send, so this is a note in its place; link to it in your reply instead", megabytes(file.Size), megabytes(maxUpload))}), nil
	}

	// The caption, as Telegram's HTML, when it's one message, which fits, or
	// a message before it
	var html, plain string
	if caption != "" {
		if p := parts(caption, maxCaption); len(p) == 1 {
			html, plain = p[0].html, p[0].plain
		} else {
			sent, err := t.Send(ctx, address, caption)
			if result = append(result, sent...); err != nil {
				return result, err
			}
		}
	}
	sent, err := t.upload(ctx, address, file, name, open, html, "HTML")
	if err != nil && html != "" && strings.Contains(err.Error(), "can't parse entities") {
		sent, err = t.upload(ctx, address, file, name, open, plain, "")
	}
	if err != nil {
		return result, err
	}
	return append(result, messaging.Sent{ID: messageID(sent), File: name, Caption: html != ""}), nil
}

// upload opens the file, and sends it, with its caption, which is in the
// parse mode, when it has one, by the method for its kind, and returns the
// message it was sent as, opening it, and sending it, again, when it's rate
// limited, after waiting as long as it says, for a while
func (t *Telegram) upload(ctx context.Context, address string, file messaging.File, name string, open func() (io.ReadCloser, error), caption, parseMode string) (message, error) {
	return retry(ctx, func() (message, error) {
		return t.uploadOnce(ctx, address, file, name, open, caption, parseMode)
	})
}

// uploadOnce opens the file, and sends it, once
func (t *Telegram) uploadOnce(ctx context.Context, address string, file messaging.File, name string, open func() (io.ReadCloser, error), caption, parseMode string) (message, error) {
	content, err := open()
	if err != nil {
		return message{}, err
	}
	defer content.Close()
	if caption == "" {
		parseMode = ""
	}
	f := types.File{Path: name, Body: io.NopCloser(content), ContentType: file.Type}
	switch kind(file) {
	case "photo":
		return upload[message](ctx, t.client, "sendPhoto", sendPhotoRequest{ChatID: address, Photo: f, Caption: caption, ParseMode: parseMode})
	case "voice":
		return upload[message](ctx, t.client, "sendVoice", sendVoiceRequest{ChatID: address, Voice: f, Caption: caption, ParseMode: parseMode})
	case "audio":
		return upload[message](ctx, t.client, "sendAudio", sendAudioRequest{ChatID: address, Audio: f, Caption: caption, ParseMode: parseMode})
	}
	return upload[message](ctx, t.client, "sendDocument", sendDocumentRequest{ChatID: address, Document: f, Caption: caption, ParseMode: parseMode})
}

// messageID returns the message's identifier, as text
func messageID(m message) string {
	return strconv.FormatInt(m.ID, 10)
}

// Edit changes the text of the message, which the bot sent, to the text,
// as it is, without formatting, and does nothing when it's the same
func (t *Telegram) Edit(ctx context.Context, address, id, text string) (err error) {
	ctx, endSpan := otel.StartSpan(t.tracer, ctx, "telegram.Edit",
		attribute.String("arg.address", address),
		attribute.String("arg.id", id),
		attribute.Int("arg.text", len(text)),
	)
	defer func() { endSpan(err) }()

	messageID, err := strconv.ParseInt(id, 10, 64)
	if err != nil {
		return llm.ErrBadParameter.Withf("invalid message id %q", id)
	}
	_, err = call[json.RawMessage](ctx, t.client, "editMessageText", editMessageTextRequest{ChatID: address, MessageID: messageID, Text: text})
	if err != nil && strings.Contains(err.Error(), "message is not modified") {
		return nil
	}
	return err
}

// Delete deletes the message, which the bot sent
func (t *Telegram) Delete(ctx context.Context, address, id string) (err error) {
	ctx, endSpan := otel.StartSpan(t.tracer, ctx, "telegram.Delete",
		attribute.String("arg.address", address),
		attribute.String("arg.id", id),
	)
	defer func() { endSpan(err) }()

	messageID, err := strconv.ParseInt(id, 10, 64)
	if err != nil {
		return llm.ErrBadParameter.Withf("invalid message id %q", id)
	}
	_, err = call[bool](ctx, t.client, "deleteMessage", deleteMessageRequest{ChatID: address, MessageID: messageID})
	return err
}

// Typing shows "typing…" in the chat, for five seconds, or until a message
// is sent. It isn't shown again, when it's rate limited, as it's shown again
// soon anyway.
func (t *Telegram) Typing(ctx context.Context, address string) error {
	_, err := callOnce[bool](ctx, t.client, "sendChatAction", sendChatActionRequest{ChatID: address, Action: "typing"})
	return err
}

///////////////////////////////////////////////////////////////////////////////
// PRIVATE FUNCTIONS

// kind returns how the file is sent: as a photo, a voice message, audio,
// or a document
func kind(file messaging.File) string {
	mediaType, _, err := mime.ParseMediaType(file.Type)
	if err != nil {
		return "document"
	}
	switch mediaType {
	case "image/jpeg", "image/png", "image/webp":
		if file.Size <= maxPhoto {
			return "photo"
		}
	case "audio/ogg", "audio/opus":
		return "voice"
	case "audio/mpeg", "audio/mp3", "audio/mp4", "audio/m4a", "audio/x-m4a":
		return "audio"
	}
	return "document"
}

// fileName returns the file's name, or one of its type, such as file.png,
// when it has none
func fileName(file messaging.File) string {
	if name := strings.TrimSpace(file.Name); name != "" {
		return name
	}
	if extensions, _ := mime.ExtensionsByType(file.Type); len(extensions) > 0 {
		return "file" + extensions[0]
	}
	return "file"
}

// megabytes returns the size, in megabytes, such as 61.2 MB
func megabytes(size int64) string {
	return fmt.Sprintf("%.1f MiB", float64(size)/(1<<20))
}

// toMessage returns the message, as messaging has it, and whether it's one
// a person sent, with text
func (t *Telegram) toMessage(ctx context.Context, group []*message) (messaging.Message, bool) {
	m := group[0]
	if m == nil || m.From == nil || m.From.IsBot {
		return messaging.Message{}, false
	}
	address := strconv.FormatInt(m.Chat.ID, 10)
	result := messaging.Message{
		Address: address,
		Title:   chatTitle(m.Chat),
		From:    strings.TrimSpace(m.From.FirstName + " " + m.From.LastName),
		Text:    m.Text,
		Time:    time.Unix(m.Date, 0).UTC(),
	}
	for _, other := range group {
		if result.Text == "" && strings.TrimSpace(other.Caption) != "" {
			result.Text, result.Caption = other.Caption, true
		}
	}
	result.Code = startCode(m.Text)

	// A location, or place, which was shared in a chat with the person
	// alone, is where they are. One which is live is where they were when
	// they started sharing it, as its updates, which are edits, aren't
	// received.
	if m.Chat.Type == "private" {
		if l := m.Location; l != nil {
			result.Position = &messaging.Position{Lat: l.Latitude, Lon: l.Longitude}
		} else if v := m.Venue; v != nil {
			result.Position = &messaging.Position{Lat: v.Location.Latitude, Lon: v.Location.Longitude}
		}
	}

	// The files sent with it, and the others of its album, named after
	// when they were sent, in the person's time zone, unless they were sent
	// with names, which are downloaded once they're opened, so a chat which
	// isn't connected has nothing downloaded, apart from those which are
	// too large for a bot to download, which say so
	var all []attachment
	for _, other := range group {
		all = append(all, attachments(other)...)
	}
	count := make(map[string]int)
	for _, a := range all {
		count[a.label]++
	}
	numbers := make(map[string]int)
	sent := result.Time.In(t.location())
	for _, a := range all {
		number := 0
		if count[a.label] > 1 {
			numbers[a.label]++
			number = numbers[a.label]
		}
		caption := ""
		if result.Caption {
			// The caption of an album is of all its files
			caption = result.Text
		}
		attachment := messaging.Attachment{Name: a.name(sent, number), Type: a.Type, Size: a.Size, Description: a.description(caption)}
		if a.Size > maxDownload {
			attachment.Unavailable = fmt.Sprintf("it's too large (%s), as a bot can only download files of up to %s", megabytes(a.Size), megabytes(maxDownload))
		} else {
			attachment.Open = t.opener(a.fileID)
		}
		result.Attachments = append(result.Attachments, attachment)
	}
	if strings.TrimSpace(result.Text) == "" && len(result.Attachments) == 0 && result.Position == nil {
		return messaging.Message{}, false
	}
	return result, true
}

// attachment is a file sent with a message, by its file's identifier, and
// its unique identifier, with the name it was sent with, or none, the kind
// of file it is, which a name is made from, what it is, its type, and size,
// and how long it is, in seconds, when it's audio, or video
type attachment struct {
	fileID   string
	uniqueID string
	given    string
	label    string
	what     string
	duration int
	Type     string
	Size     int64
}

// describe returns the description of a file: its caption, which it was
// sent with, when it has one, and what it is, such as a photo which was
// compressed
func describe(caption, description string) string {
	caption = strings.Join(strings.Fields(caption), " ")
	switch {
	case caption == "":
		return description
	case description == "":
		return caption
	case strings.ContainsAny(caption[len(caption)-1:], ".!?"):
		return caption + " " + description
	}
	return caption + ". " + description
}

// compressedPhoto is the description of a photo, which Telegram compressed
const compressedPhoto = "A photo, which Telegram compressed, so small text in it can be hard to read; sent as a file, rather than a photo, it's full size"

// attachments returns the files sent with the message: its photo, as its
// largest size, a document, a voice message, audio, a video, or a video
// message, with their names, when they were sent with them, what they are,
// and their types, or ones for their kind, when they have none
func attachments(m *message) []attachment {
	var result []attachment
	if len(m.Photo) > 0 {
		largest := m.Photo[0]
		for _, size := range m.Photo[1:] {
			if int64(size.Width)*int64(size.Height) > int64(largest.Width)*int64(largest.Height) {
				largest = size
			}
		}
		result = append(result, attachment{fileID: largest.FileID, uniqueID: largest.FileUniqueID, label: "photo", Type: "image/jpeg", Size: largest.FileSize, what: compressedPhoto})
	}
	for _, item := range []struct {
		media *media
		label string
		kind  string
		what  string
	}{
		{m.Document, "document", "", "A document"},
		{m.Voice, "voice-note", "audio/ogg", "A voice message"},
		{m.Audio, "audio", "audio/mpeg", "Audio"},
		{m.Video, "video", "video/mp4", "A video"},
		{m.VideoNote, "video-note", "video/mp4", "A video message"},
	} {
		if item.media == nil || item.media.FileID == "" {
			continue
		}
		// A document's type, when Telegram doesn't know it, is empty, so
		// it's detected from its content, and name, rather than guessed
		mimeType := strings.TrimSpace(item.media.MimeType)
		if mimeType == "application/octet-stream" {
			mimeType = ""
		}
		if mimeType == "" {
			mimeType = item.kind
		}
		result = append(result, attachment{
			fileID:   item.media.FileID,
			uniqueID: item.media.FileUniqueID,
			given:    strings.TrimSpace(item.media.FileName),
			label:    item.label,
			Type:     mimeType,
			Size:     item.media.FileSize,
			what:     item.what,
			duration: item.media.Duration,
		})
	}
	return result
}

// name returns the file's name, which is the one it was sent with, or one
// of its kind, and when it was sent, in the time zone, such as
// voice-note-2026-11-08-1035.ogg, with its number, when the message has
// more than one of its kind, such as photo-2026-11-08-1035-2.jpg
func (a attachment) name(sent time.Time, number int) string {
	if a.given != "" {
		return a.given
	}
	name := a.label + "-" + sent.Format("2006-01-02-1504")
	if number > 0 {
		name += "-" + strconv.Itoa(number)
	}
	if extensions, _ := mime.ExtensionsByType(a.Type); len(extensions) > 0 {
		name += preferredExtension(a.Type, extensions)
	}
	return name
}

// description returns what the file is: its caption, when it was sent with
// one, what it is, such as a voice message, how long it is, when it's
// audio, or video, and its identifier on Telegram
func (a attachment) description(caption string) string {
	what := a.what
	if a.duration > 0 {
		what += ", " + duration(a.duration) + " long"
	}
	if a.uniqueID != "" {
		what += ", Telegram file " + a.uniqueID
	}
	return describe(caption, what)
}

// duration returns the seconds, as a duration people read, such as 9
// seconds, or 1 minute 5 seconds
func duration(seconds int) string {
	plural := func(n int, unit string) string {
		if n == 1 {
			return "1 " + unit
		}
		return strconv.Itoa(n) + " " + unit + "s"
	}
	switch {
	case seconds < 60:
		return plural(seconds, "second")
	case seconds%60 == 0:
		return plural(seconds/60, "minute")
	}
	return plural(seconds/60, "minute") + " " + plural(seconds%60, "second")
}

// preferredExtension returns the extension of the type, such as .ogg for
// audio/ogg, rather than the first the system knows, which can be unusual
func preferredExtension(mimeType string, extensions []string) string {
	preferred := map[string]string{"audio/ogg": ".ogg", "audio/mpeg": ".mp3", "video/mp4": ".mp4", "image/jpeg": ".jpg"}
	if ext, ok := preferred[mimeType]; ok {
		return ext
	}
	return extensions[0]
}

// opener returns the function which opens the file with the identifier,
// which is downloaded as it's read
func (t *Telegram) opener(fileID string) func(context.Context) (io.ReadCloser, error) {
	return func(ctx context.Context) (io.ReadCloser, error) {
		f, err := call[file](ctx, t.client, "getFile", getFileRequest{FileID: fileID})
		if err != nil {
			return nil, err
		} else if f.FilePath == "" {
			return nil, llm.ErrNotFound.Withf("telegram file %q", fileID)
		}
		// The download is read as it's received, and stops, as its request
		// is cancelled, once it's closed, whether or not it was all read,
		// so it doesn't wait for a reader which went away
		ctx, cancel := context.WithCancel(ctx)
		r, w := io.Pipe()
		go func() {
			defer cancel()
			w.CloseWithError(download(ctx, t.client, f.FilePath, func(body io.Reader) error {
				_, err := io.Copy(w, body)
				return err
			}))
		}()
		return &downloading{PipeReader: r, cancel: cancel}, nil
	}
}

// downloading is a file which is being downloaded, as it's read, whose
// download is cancelled once it's closed
type downloading struct {
	*io.PipeReader
	cancel context.CancelFunc
}

func (d *downloading) Close() error {
	d.cancel()
	return d.PipeReader.Close()
}

// chatTitle returns the chat's name: a group's title, or the person's
func chatTitle(c chat) string {
	if c.Title != "" {
		return c.Title
	}
	if name := strings.TrimSpace(c.FirstName + " " + c.LastName); name != "" {
		return name
	}
	return c.Username
}

// startCode returns the code of a /start command, such as /start code, or
// /start@bot code, in a group, which the bot's link sends, or none
func startCode(text string) string {
	fields := strings.Fields(text)
	if len(fields) != 2 {
		return ""
	}
	command, _, _ := strings.Cut(fields[0], "@")
	if command != "/start" {
		return ""
	}
	return fields[1]
}

// split returns the text in parts of at most n characters, broken after
// the last paragraph, line, or word in each, when there is one
func split(text string, n int) []string {
	var parts []string
	for utf8.RuneCountInString(text) > n {
		// The first n characters, and where to break them
		end := 0
		for range n {
			_, size := utf8.DecodeRuneInString(text[end:])
			end += size
		}
		head := text[:end]
		cut := end
		for _, sep := range []string{"\n\n", "\n", " "} {
			if i := strings.LastIndex(head, sep); i > 0 {
				cut = i + len(sep)
				break
			}
		}
		if part := strings.TrimSpace(text[:cut]); part != "" {
			parts = append(parts, part)
		}
		text = text[cut:]
	}
	if part := strings.TrimSpace(text); part != "" {
		parts = append(parts, part)
	}
	return parts
}

// SetLocation sets the function which returns the time zone the names of
// files which were sent without names are in, such as the person's, or nil,
// when it isn't known, when they're in UTC
func (t *Telegram) SetLocation(fn func() *time.Location) {
	t.zone = fn
}

// location returns the time zone files' names are in
func (t *Telegram) location() *time.Location {
	if t.zone != nil {
		if loc := t.zone(); loc != nil {
			return loc
		}
	}
	return time.UTC
}
