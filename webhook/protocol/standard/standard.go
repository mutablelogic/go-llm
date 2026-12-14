// Package standard is the Standard Webhooks protocol, which Svix sends, and
// so services such as AgentMail, Clerk and Resend: a call has its message's
// identifier, its time, and its signatures, in webhook-id,
// webhook-timestamp, and webhook-signature, or in svix-id, svix-timestamp
// and svix-signature, as Svix names them. A signature is v1, a comma, and
// the base64 HMAC-SHA256 of "<id>.<timestamp>.<body>", whose key is the
// secret, without its whsec_ prefix, decoded from base64. There are more
// than one, separated by spaces, as a secret is changed. A call is too old
// after five minutes.
//
// A service can check the URL first, as AgentMail's MCP Events do, with a
// signed call which has a webhook-challenge header, and the challenge in its
// body, which the response echoes, as {"challenge": "..."}.
//
// https://www.standardwebhooks.com
// https://github.com/standard-webhooks/standard-webhooks/blob/main/spec/standard-webhooks.md
package standard

import (
	"bytes"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	// Packages
	llm "github.com/mutablelogic/go-llm"
	common "github.com/mutablelogic/go-llm/webhook/protocol/common"
)

///////////////////////////////////////////////////////////////////////////////
// TYPES

// Protocol is the Standard Webhooks protocol
type Protocol struct{}

///////////////////////////////////////////////////////////////////////////////
// GLOBALS

const (
	// Name is the protocol's name
	Name = "standard"

	headerID        = "Webhook-Id"
	headerTimestamp = "Webhook-Timestamp"
	headerSignature = "Webhook-Signature"
	headerChallenge = "Webhook-Challenge"

	// Svix's names of the headers
	svixID        = "Svix-Id"
	svixTimestamp = "Svix-Timestamp"
	svixSignature = "Svix-Signature"

	// secretPrefix is the prefix of a secret, before its key in base64
	secretPrefix = "whsec_"

	// tolerance is how far from now a signature's time can be
	tolerance = 5 * time.Minute

	// maxChallenge is the largest body of a call which checks the URL
	maxChallenge = 64 << 10
)

// now returns the time, which tests change
var now = time.Now

///////////////////////////////////////////////////////////////////////////////
// LIFECYCLE

// New returns the protocol
func New() Protocol { return Protocol{} }

///////////////////////////////////////////////////////////////////////////////
// PUBLIC METHODS

func (Protocol) Name() string { return Name }

func (Protocol) Headers() []string {
	return []string{headerID, headerTimestamp, headerSignature, svixID, svixTimestamp, svixSignature}
}

// Handshake returns {"challenge": "..."}, and true, when the call checks the
// URL, with a webhook-challenge header, and the challenge in its body, and
// is signed with the secret, when there is one. Its body is read, and put
// back, so a call which isn't one is read again.
func (p Protocol) Handshake(r *http.Request, secret string) ([]byte, bool) {
	if r.Method != http.MethodPost || r.Header.Get(headerChallenge) == "" || r.Body == nil {
		return nil, false
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, maxChallenge+1))
	r.Body = replay{Reader: io.MultiReader(bytes.NewReader(body), r.Body), Closer: r.Body}
	if err != nil || len(body) > maxChallenge {
		return nil, false
	}
	var challenge struct {
		Type      string `json:"type"`
		Challenge string `json:"challenge"`
	}
	if err := json.Unmarshal(body, &challenge); err != nil || challenge.Type != "verification" || challenge.Challenge == "" {
		return nil, false
	}
	if secret != "" && p.Verify(r.Header, body, secret) != nil {
		return nil, false
	}
	response, err := json.Marshal(map[string]string{"challenge": challenge.Challenge})
	if err != nil {
		return nil, false
	}
	return response, true
}

// Check returns nil when the call is a POST, with a message identifier, as
// every call of the protocol is
func (Protocol) Check(method string, header http.Header) error {
	if method != http.MethodPost {
		return llm.ErrBadParameter.Withf("the call is a %s, and Standard Webhooks' are a POST", method)
	}
	if id, _, _ := values(header); id == "" {
		return llm.ErrBadParameter.Withf("the call has no %s, or %s, which Standard Webhooks' have", headerID, svixID)
	}
	return nil
}

func (Protocol) Decode(header http.Header, body []byte) (json.RawMessage, error) {
	return common.Decode(header, body)
}

// Verify returns nil when one of the call's v1 signatures is the HMAC-SHA256
// of its identifier, its time, and the body, with the secret, and its time
// is within five minutes of now
func (Protocol) Verify(header http.Header, body []byte, secret string) error {
	if secret == "" {
		return common.NoSecret()
	}
	id, timestamp, signatures := values(header)
	seconds, err := strconv.ParseInt(timestamp, 10, 64)
	if id == "" || err != nil || signatures == "" {
		return llm.ErrForbidden.Withf("the call has no %s, %s and %s, or Svix's", headerID, headerTimestamp, headerSignature)
	}
	if age := now().Sub(time.Unix(seconds, 0)); age > tolerance || age < -tolerance {
		return llm.ErrForbidden.Withf("the call's %s is %s, more than %s from now", headerTimestamp, time.Unix(seconds, 0).UTC().Format(time.RFC3339), tolerance)
	}
	expected := sign(secret, id, timestamp, body)
	for _, signature := range strings.Fields(signatures) {
		version, value, _ := strings.Cut(signature, ",")
		if version != "v1" {
			continue
		}
		if decoded, err := base64.StdEncoding.DecodeString(value); err == nil && common.Equal(decoded, expected) {
			return nil
		}
	}
	return llm.ErrForbidden.Withf("the call's %s isn't the body's, with the webhook's secret", headerSignature)
}

// Sample returns a call with a type, and its identifier, which is the
// delivery
func (Protocol) Sample(delivery string) (http.Header, []byte) {
	header, body := common.Sample(map[string]any{"type": "test", "event_id": delivery})
	header.Set(headerID, delivery)
	return header, body
}

// Sign sets webhook-timestamp, of now, and webhook-signature, and
// webhook-id, when the call has none, or Svix's, when its identifier is in
// svix-id
func (Protocol) Sign(header http.Header, body []byte, secret string) {
	names := [3]string{headerID, headerTimestamp, headerSignature}
	if header.Get(headerID) == "" && header.Get(svixID) != "" {
		names = [3]string{svixID, svixTimestamp, svixSignature}
	}
	id := header.Get(names[0])
	if id == "" {
		id = "msg_" + rand.Text()
		header.Set(names[0], id)
	}
	timestamp := strconv.FormatInt(now().Unix(), 10)
	header.Set(names[1], timestamp)
	header.Set(names[2], "v1,"+base64.StdEncoding.EncodeToString(sign(secret, id, timestamp, body)))
}

// Identify returns what happened, from the body's event_type, such as
// AgentMail's webhooks have, name, such as MCP Events have, or type, such
// as Standard Webhooks' have, and the delivery, from the body's event_id,
// or eventId, which is the same for an event sent to more than one webhook,
// or else the call's identifier, which is the same as it's sent again
func (Protocol) Identify(header http.Header, values json.RawMessage) (string, string) {
	event := first(values, "event_type", "name", "type")
	delivery := first(values, "event_id", "eventId")
	if delivery == "" {
		delivery = header.Get(headerID)
	}
	if delivery == "" {
		delivery = header.Get(svixID)
	}
	return event, delivery
}

///////////////////////////////////////////////////////////////////////////////
// PRIVATE FUNCTIONS

// values returns the call's identifier, time, and signatures, from its
// headers, or Svix's
func values(header http.Header) (id, timestamp, signatures string) {
	if id = header.Get(headerID); id != "" {
		return id, header.Get(headerTimestamp), header.Get(headerSignature)
	}
	return header.Get(svixID), header.Get(svixTimestamp), header.Get(svixSignature)
}

// sign returns the HMAC-SHA256 of the identifier, the time, and the body,
// with the secret's key, which is its base64, after whsec_, or the secret,
// when it isn't base64
func sign(secret, id, timestamp string, body []byte) []byte {
	key := strings.TrimPrefix(secret, secretPrefix)
	if decoded, err := base64.StdEncoding.DecodeString(key); err == nil && len(decoded) > 0 {
		key = string(decoded)
	}
	return common.HMAC(key, []byte(id+"."+timestamp+"."), body)
}

// replay is a body which was read, and is read again, which closes the
// body it was
type replay struct {
	io.Reader
	io.Closer
}

// first returns the first of the body's fields which it has
func first(values json.RawMessage, fields ...string) string {
	for _, field := range fields {
		if value := common.Field(values, field); value != "" {
			return value
		}
	}
	return ""
}
