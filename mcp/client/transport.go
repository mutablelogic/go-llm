package client

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"sync/atomic"

	// Packages
	sdkmcp "github.com/modelcontextprotocol/go-sdk/mcp"
	goauth "github.com/mutablelogic/go-auth"
	authclient "github.com/mutablelogic/go-auth/auth/httpclient"
	llm "github.com/mutablelogic/go-llm"
	oauth2 "golang.org/x/oauth2"
)

///////////////////////////////////////////////////////////////////////////////
// TYPES

// sameOrigin is a transport which sends only the requests to the origin,
// which is the scheme, host and port, of the server's URL, so the
// credentials, such as a bearer token, and headers, which the transport it
// wraps adds, aren't sent to another, such as by a redirect, or an SSE
// message endpoint, which the server says
type sameOrigin struct {
	origin string
	next   http.RoundTripper
}

var _ http.RoundTripper = (*sameOrigin)(nil)

// call is a call of a tool, or a prompt, or a read of a resource, of a
// session, whose requests have it in their context, so the challenge of
// one which isn't authorized is the call's, rather than another request's,
// as is that of a token which can't be refreshed, which it couldn't be
// sent with
type call struct {
	session   *sdkmcp.ClientSession
	challenge atomic.Pointer[authclient.AuthError]
	refused   atomic.Pointer[authclient.AuthError]
}

// callKey is the key of a call in its requests' context
type callKey struct{}

///////////////////////////////////////////////////////////////////////////////
// PRIVATE METHODS

// withCall returns the context of a call's requests, of the session, and
// the call
func withCall(ctx context.Context, session *sdkmcp.ClientSession) (context.Context, *call) {
	c := &call{session: session}
	return context.WithValue(ctx, callKey{}, c), c
}

// callOf returns the call of a request's context, or nil
func callOf(ctx context.Context) *call {
	c, _ := ctx.Value(callKey{}).(*call)
	return c
}

// httpClient returns the HTTP client of the MCP SDK's requests, which is a
// copy of go-client's, with its transports, such as its user agent, headers,
// token, and tracing, which only send requests to the server's origin, and
// which isn't redirected to another, but without its timeout, as the
// streams of an MCP session last as long as it does, and are cancelled with
// its context
func (c *Client) httpClient() *http.Client {
	httpClient := *c.Client.Client.Client
	httpClient.Timeout = 0
	origin := originOf(c.endpoint)
	next := httpClient.Transport
	if next == nil {
		next = http.DefaultTransport
	}
	httpClient.Transport = &sameOrigin{origin: origin, next: &authorized{client: c, next: next}}
	httpClient.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if originOf(req.URL.String()) != origin {
			return llm.ErrBadParameter.Withf("%s redirected to another origin, %s", c.endpoint, req.URL.Redacted())
		} else if len(via) >= 10 {
			return llm.ErrBadParameter.Withf("%s redirected too many times", c.endpoint)
		}
		return nil
	}
	return &httpClient
}

// transports returns the MCP SDK's transports of the server, in the order
// they're tried, as it's connected: streamable HTTP, of the 2025-03-26
// protocol, and then SSE, of the 2024-11-05 protocol, for a server which
// hasn't it, which share an HTTP client
func (c *Client) transports() []sdkmcp.Transport {
	httpClient := c.httpClient()
	return []sdkmcp.Transport{
		&sdkmcp.StreamableClientTransport{Endpoint: c.endpoint, HTTPClient: httpClient},
		&sdkmcp.SSEClientTransport{Endpoint: c.endpoint, HTTPClient: httpClient},
	}
}

// authorized is a transport which authorizes the requests to the server,
// with the client's token, as a bearer token, when it has a source of one,
// and keeps the challenge of a request which isn't authorized, so a
// connection which fails says how it's authorized
type authorized struct {
	client *Client
	next   http.RoundTripper
}

// RoundTrip authorizes the request, with the token, when there's one, and
// keeps the challenge of its response, when it isn't authorized
func (t *authorized) RoundTrip(req *http.Request) (*http.Response, error) {
	if t.client.tokens != nil {
		token, err := t.client.tokens.Token()
		if err != nil {
			if req.Body != nil {
				_ = req.Body.Close()
			}
			if rejected(err) {
				// Its token can't be refreshed, as the authorization server
				// rejected it, such as when it was revoked, or it has no
				// refresh token, so it needs to be authorized again, rather
				// than tried again
				challenge := &authclient.AuthError{Scheme: "Bearer", Params: url.Values{"error": {"invalid_token"}, "error_description": {err.Error()}}}
				t.client.challenge.Store(challenge)
				t.client.refused.Store(challenge)
				if call := callOf(req.Context()); call != nil {
					call.refused.Store(challenge)
				}
			}
			return nil, llm.ErrServiceUnavailable.Withf("token: %v", err)
		}
		req = req.Clone(req.Context())
		token.SetAuthHeader(req)
	}
	response, err := t.next.RoundTrip(req)
	if err == nil && response.StatusCode == http.StatusUnauthorized {
		challenge := authclient.ParseChallenge(response.Header)
		if challenge == nil {
			challenge = &authclient.AuthError{Scheme: "Bearer"}
		}
		t.client.challenge.Store(challenge)
		if call := callOf(req.Context()); call != nil {
			// The call's own request, rather than another's, which needs a
			// client without a token to be signed in to, as it's said, while
			// it's still the session, before the SDK can end it
			call.challenge.Store(challenge)
			if t.client.tokens == nil {
				t.client.require(call.session, challenge)
			}
		}
	}
	return response, err
}

// RoundTrip sends the request, when it's to the origin, before the
// transport it wraps adds its credentials, and headers, or returns an error
func (t *sameOrigin) RoundTrip(req *http.Request) (*http.Response, error) {
	if originOf(req.URL.String()) != t.origin {
		if req.Body != nil {
			_ = req.Body.Close()
		}
		return nil, llm.ErrBadParameter.Withf("request to %s isn't to the server's origin, %s", req.URL.Redacted(), t.origin)
	}
	return t.next.RoundTrip(req)
}

///////////////////////////////////////////////////////////////////////////////
// PRIVATE FUNCTIONS

// originOf returns the origin of the URL, which is its scheme, host and
// port, with the scheme's default port, when it has none, in lower case,
// or nothing, when it isn't a URL
func originOf(rawURL string) string {
	u, err := url.Parse(rawURL)
	if err != nil || u.Hostname() == "" {
		return ""
	}
	scheme := strings.ToLower(u.Scheme)
	port := u.Port()
	if port == "" {
		switch scheme {
		case "https":
			port = "443"
		case "http":
			port = "80"
		}
	}
	return scheme + "://" + strings.ToLower(u.Hostname()) + ":" + port
}

// rejected returns true when the error is the authorization server's
// rejection of a token's refresh, or of the client, or go-auth's, as an
// expired token has no refresh token, which trying again doesn't change,
// rather than one, such as a timeout, which it can
func rejected(err error) bool {
	var retrieve *oauth2.RetrieveError
	if !errors.As(err, &retrieve) {
		// go-auth's refresher says a token which can't be refreshed, or
		// whose refresh is refused, is a bad parameter, and one which
		// failed, such as with a timeout, is unavailable
		return errors.Is(err, goauth.ErrBadParameter)
	}
	switch retrieve.ErrorCode {
	case "invalid_grant", "invalid_client", "unauthorized_client":
		return true
	case "":
		return retrieve.Response != nil && (retrieve.Response.StatusCode == http.StatusBadRequest || retrieve.Response.StatusCode == http.StatusUnauthorized)
	}
	return false
}
