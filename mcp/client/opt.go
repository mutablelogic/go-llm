package client

import (
	"context"
	"strings"

	// Packages
	sdkmcp "github.com/modelcontextprotocol/go-sdk/mcp"
	authclient "github.com/mutablelogic/go-auth/auth/httpclient"
	client "github.com/mutablelogic/go-client"
	llm "github.com/mutablelogic/go-llm"
	schema "github.com/mutablelogic/go-llm/mcp/schema"
	oauth2 "golang.org/x/oauth2"
)

///////////////////////////////////////////////////////////////////////////////
// TYPES

// Opt is an option of a client
type Opt func(*opt) error

type opt struct {
	// The name, and version, of the client, which the server is told, as it
	// connects
	name, version string

	// The options of go-client, which apply to the client's requests
	clientopts []client.ClientOpt

	// Called when the client is connected, or disconnected, or nil
	change ChangeFunc

	// Called when the server says its tools changed, or nil
	toolsChanged func()

	// The source of the token the server's requests are authorized with,
	// which is refreshed, as it expires, or nil
	tokens oauth2.TokenSource

	// Makes the transport of each connection, rather than the server's URL,
	// or nil
	transport TransportFunc

	// The challenge of a call of a client it replaces, which wasn't
	// authorized, or nil
	required *authclient.AuthError
}

// TransportFunc returns a new transport to the server, for each time it's
// connected, such as one which is in memory, to a server in the same
// process, with Server.InMemoryTransport
type TransportFunc func(context.Context) (sdkmcp.Transport, error)

// ChangeFunc is called, without a lock, when the client is connected, with
// the server, as it said, or disconnected, with nil, and why, when it
// wasn't disconnected, such as when the server closed the session
type ChangeFunc func(server *sdkmcp.Implementation, err error)

///////////////////////////////////////////////////////////////////////////////
// LIFECYCLE

func (o *opt) apply(opts []Opt) error {
	o.defaults()

	// Apply options
	for _, fn := range opts {
		if err := fn(o); err != nil {
			return err
		}
	}

	// Return success
	return nil
}

func (o *opt) defaults() {
	o.name = schema.DefaultName
	o.version = schema.DefaultVersion
	o.clientopts = nil
	o.change = nil
	o.toolsChanged = nil
	o.tokens = nil
	o.transport = nil
}

///////////////////////////////////////////////////////////////////////////////
// OPTIONS

// WithName is the name, and version, of the client, which the server is
// told, as it connects, rather than schema.DefaultName, and
// schema.DefaultVersion. The version can be empty.
func WithName(name, version string) Opt {
	return func(o *opt) error {
		// Trimmed into its own, so the option can be used more than once,
		// at once
		name, version := strings.TrimSpace(name), strings.TrimSpace(version)
		if name == "" {
			return llm.ErrBadParameter.With("name is required")
		}
		o.name, o.version = name, version
		return nil
	}
}

// WithChange is called when the client is connected, or disconnected,
// without a lock, which it isn't when a connection fails, or it's
// disconnected when it isn't connected
func WithChange(fn ChangeFunc) Opt {
	return func(o *opt) error {
		o.change = fn
		return nil
	}
}

// WithToolsChanged is called when the server says its tools, or its
// prompts, changed, so they're listed again, without a lock
func WithToolsChanged(fn func()) Opt {
	return func(o *opt) error {
		o.toolsChanged = fn
		return nil
	}
}

// WithTokenSource is the source of the token the server's requests are
// authorized with, as a bearer token, such as one which is refreshed, as
// it expires, which is only sent to the server's origin
func WithTokenSource(tokens oauth2.TokenSource) Opt {
	return func(o *opt) error {
		o.tokens = tokens
		return nil
	}
}

// WithRequired makes the client need to be authorized, as the challenge,
// of a call of a client of the server it replaces, says, so it isn't
// connected without a token, as Required says, unless it has one, with
// WithTokenSource
func WithRequired(challenge *authclient.AuthError) Opt {
	return func(o *opt) error {
		o.required = challenge
		return nil
	}
}

// WithTransport connects to the server with the transport the function
// returns, each time it's connected, rather than its URL, which is then
// any URL which names it, such as memory://weatherapi. Its requests aren't
// authorized, nor are go-client's options applied to them.
func WithTransport(fn TransportFunc) Opt {
	return func(o *opt) error {
		if fn == nil {
			return llm.ErrBadParameter.With("missing transport")
		}
		o.transport = fn
		return nil
	}
}

// WithClientOpts are options of go-client, such as client.OptHeader,
// client.OptUserAgent, client.OptReqToken, or client.OptTracer, which
// apply to the client's requests, and so to those of the MCP SDK. Its
// timeout, with client.OptTimeout, applies to its own requests, but not
// to an MCP session's, whose streams last as long as the session, and are
// cancelled with its context.
func WithClientOpts(opts ...client.ClientOpt) Opt {
	return func(o *opt) error {
		o.clientopts = append(o.clientopts, opts...)
		return nil
	}
}
