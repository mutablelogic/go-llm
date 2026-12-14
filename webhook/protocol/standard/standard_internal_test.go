package standard

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	// Packages
	llm "github.com/mutablelogic/go-llm"
	assert "github.com/stretchr/testify/assert"
	require "github.com/stretchr/testify/require"
)

// Svix's example, whose signature is known
// https://docs.svix.com/receiving/verifying-payloads/how-manual
const (
	exampleSecret    = "whsec_MfKQ9r8GKYqrTwjUPD8ILPZIo2LaLaSw"
	exampleID        = "msg_p5jXN8AQM9LWM0D4loKWxJek"
	exampleTime      = 1614265330
	exampleBody      = `{"test": 2432232314}`
	exampleSignature = "v1,g0hM9SsE+OTPJTGt/tmIKtSyZlE3uFJELVlNIOLJ1OE="
)

func at(t *testing.T, seconds int64) {
	t.Helper()
	now = func() time.Time { return time.Unix(seconds, 0) }
	t.Cleanup(func() { now = time.Now })
}

func headers(names [3]string, id string, seconds int64, signatures ...string) http.Header {
	header := http.Header{}
	header.Set(names[0], id)
	header.Set(names[1], strconv.FormatInt(seconds, 10))
	header.Set(names[2], strings.Join(signatures, " "))
	return header
}

var (
	standardNames = [3]string{"webhook-id", "webhook-timestamp", "webhook-signature"}
	svixNames     = [3]string{"svix-id", "svix-timestamp", "svix-signature"}
)

func Test_Verify(t *testing.T) {
	at(t, exampleTime)
	p, body := New(), []byte(exampleBody)

	// Svix's example, with either names of the headers, of one signature, or
	// more, as a secret is changed, and within five minutes
	for _, names := range [][3]string{standardNames, svixNames} {
		assert.NoError(t, p.Verify(headers(names, exampleID, exampleTime, exampleSignature), body, exampleSecret), names)
		assert.NoError(t, p.Verify(headers(names, exampleID, exampleTime, "v1,b2xk", "v1a,ignored", exampleSignature), body, exampleSecret), names)
	}
	at(t, exampleTime+299)
	assert.NoError(t, p.Verify(headers(standardNames, exampleID, exampleTime, exampleSignature), body, exampleSecret))

	// Not, when it's too old, or too new, or the body, identifier, or secret
	// isn't, or it's missing
	at(t, exampleTime+301)
	assert.ErrorIs(t, p.Verify(headers(standardNames, exampleID, exampleTime, exampleSignature), body, exampleSecret), llm.ErrForbidden)
	at(t, exampleTime-301)
	assert.ErrorIs(t, p.Verify(headers(standardNames, exampleID, exampleTime, exampleSignature), body, exampleSecret), llm.ErrForbidden)
	at(t, exampleTime)
	assert.ErrorIs(t, p.Verify(headers(standardNames, exampleID, exampleTime, exampleSignature), append(body, ' '), exampleSecret), llm.ErrForbidden)
	assert.ErrorIs(t, p.Verify(headers(standardNames, "msg_other", exampleTime, exampleSignature), body, exampleSecret), llm.ErrForbidden)
	assert.ErrorIs(t, p.Verify(headers(standardNames, exampleID, exampleTime, exampleSignature), body, "whsec_b3RoZXI="), llm.ErrForbidden)
	assert.ErrorIs(t, p.Verify(headers(standardNames, exampleID, exampleTime, "v2,"+strings.TrimPrefix(exampleSignature, "v1,")), body, exampleSecret), llm.ErrForbidden)
	assert.ErrorIs(t, p.Verify(http.Header{}, body, exampleSecret), llm.ErrForbidden)
	assert.ErrorIs(t, p.Verify(headers(standardNames, exampleID, exampleTime, exampleSignature), body, ""), llm.ErrForbidden)
}

func Test_Sign(t *testing.T) {
	at(t, exampleTime)
	p, body := New(), []byte(exampleBody)

	// Signing Svix's example gives its signature, and a call without an
	// identifier is given one
	header := http.Header{"Webhook-Id": {exampleID}}
	p.Sign(header, body, exampleSecret)
	assert.Equal(t, exampleSignature, header.Get("webhook-signature"))
	assert.Equal(t, strconv.Itoa(exampleTime), header.Get("webhook-timestamp"))
	header = http.Header{}
	p.Sign(header, body, exampleSecret)
	assert.True(t, strings.HasPrefix(header.Get("webhook-id"), "msg_"))
	assert.NoError(t, p.Verify(header, body, exampleSecret))

	// With Svix's names, when its identifier is in svix-id
	header = http.Header{"Svix-Id": {exampleID}}
	p.Sign(header, body, exampleSecret)
	assert.Equal(t, exampleSignature, header.Get("svix-signature"))
	assert.Empty(t, header.Get("webhook-signature"))
	assert.NoError(t, p.Verify(header, body, exampleSecret))

	// A secret which isn't base64 is the key
	header = http.Header{"Webhook-Id": {exampleID}}
	p.Sign(header, body, "not base64!")
	assert.NoError(t, p.Verify(header, body, "not base64!"))
}

func Test_Check(t *testing.T) {
	p := New()
	assert.NoError(t, p.Check(http.MethodPost, http.Header{"Webhook-Id": {"msg_1"}}))
	assert.NoError(t, p.Check(http.MethodPost, http.Header{"Svix-Id": {"msg_1"}}))
	assert.ErrorIs(t, p.Check(http.MethodPost, http.Header{}), llm.ErrBadParameter)
	assert.ErrorIs(t, p.Check(http.MethodGet, http.Header{"Webhook-Id": {"msg_1"}}), llm.ErrBadParameter)

	// A sample is a call of the protocol, with its delivery
	header, body := p.Sample("d1")
	assert.NoError(t, p.Check(http.MethodPost, header))
	event, delivery := p.Identify(header, body)
	assert.Equal(t, "test", event)
	assert.Equal(t, "d1", delivery)
}

func Test_Identify(t *testing.T) {
	p := New()

	// AgentMail's webhooks: the event_type, and event_id, rather than its
	// type, or the call's identifier
	event, delivery := p.Identify(http.Header{"Svix-Id": {"msg_1"}}, []byte(`{"type":"event","event_type":"message.received","event_id":"e1"}`))
	assert.Equal(t, "message.received", event)
	assert.Equal(t, "e1", delivery)

	// MCP Events: the name, and eventId
	event, delivery = p.Identify(http.Header{"Webhook-Id": {"e2"}}, []byte(`{"eventId":"e2","name":"message.received","data":{}}`))
	assert.Equal(t, "message.received", event)
	assert.Equal(t, "e2", delivery)

	// Standard Webhooks: the type, and the call's identifier
	event, delivery = p.Identify(http.Header{"Webhook-Id": {"msg_3"}}, []byte(`{"type":"invoice.paid","data":{}}`))
	assert.Equal(t, "invoice.paid", event)
	assert.Equal(t, "msg_3", delivery)
}

// closer is a body which says whether it was closed
type closer struct {
	io.Reader
	closed bool
}

func (c *closer) Close() error { c.closed = true; return nil }

func Test_Handshake(t *testing.T) {
	at(t, exampleTime)
	p := New()
	body := `{"type":"verification","challenge":"c123"}`
	request := func(body string, sign bool) *http.Request {
		r := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(body))
		r.Header.Set("Webhook-Challenge", "c123")
		r.Header.Set("Webhook-Id", "msg_1")
		if sign {
			p.Sign(r.Header, []byte(body), exampleSecret)
		}
		return r
	}

	// A signed check of the URL is answered with its challenge
	response, ok := p.Handshake(request(body, true), exampleSecret)
	require.True(t, ok)
	assert.JSONEq(t, `{"challenge":"c123"}`, string(response))

	// Without a secret, it's answered, unsigned
	_, ok = p.Handshake(request(body, false), "")
	assert.True(t, ok)

	// Not when it isn't signed with the secret, and its body is put back,
	// to be read as a call
	r := request(body, false)
	_, ok = p.Handshake(r, exampleSecret)
	assert.False(t, ok)
	read, err := io.ReadAll(r.Body)
	require.NoError(t, err)
	assert.Equal(t, body, string(read))

	// Closing the body which is put back closes the call's
	closed := &closer{Reader: strings.NewReader(body)}
	r = request(body, false)
	r.Body = closed
	_, ok = p.Handshake(r, exampleSecret)
	assert.False(t, ok)
	require.NoError(t, r.Body.Close())
	assert.True(t, closed.closed)

	// Nor a call which isn't one
	_, ok = p.Handshake(request(`{"type":"event"}`, true), exampleSecret)
	assert.False(t, ok)
	r = httptest.NewRequest(http.MethodPost, "/", strings.NewReader(body))
	_, ok = p.Handshake(r, exampleSecret)
	assert.False(t, ok, "without a webhook-challenge header")
}
