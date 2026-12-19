package client

import (
	"context"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"

	// Packages
	sdkmcp "github.com/modelcontextprotocol/go-sdk/mcp"
	authclient "github.com/mutablelogic/go-auth/auth/httpclient"
	llm "github.com/mutablelogic/go-llm"
	oauth2 "golang.org/x/oauth2"
)

///////////////////////////////////////////////////////////////////////////////
// TYPES

// Client is a client of a remote MCP server, at its URL, whose requests are
// made with the auth package's client, of go-client, so a server which
// needs to be authorized says how, which Discover, and DiscoverWithError,
// discover
type Client struct {
	*authclient.Client

	// The URL of the server
	endpoint string

	// The name, and version, of the client, which the server is told, as it
	// connects, with WithName
	implementation sdkmcp.Implementation

	// Called when it's connected, or disconnected, or its server's tools
	// change, or nil
	change       ChangeFunc
	toolsChanged func()

	// The watches of the server's resources, and the subscriptions to
	// them, which it acknowledged
	resources     resourceWatches
	subscriptions subscriptions

	// The source of the token its requests are authorized with, or nil, and
	// the challenge of the last request which wasn't authorized, or nil
	tokens    oauth2.TokenSource
	transport TransportFunc // Makes the transport of each connection, or nil
	challenge atomic.Pointer[authclient.AuthError]

	// The challenge of a token which couldn't be refreshed, since it was
	// connected, so a session which ends says it needs to be signed in to
	refused atomic.Pointer[authclient.AuthError]

	// The challenge of a call which wasn't authorized, as it had no token,
	// such as by a server which lists its tools to anyone, but whose tools
	// need a person to sign in, which it isn't connected again without
	required atomic.Pointer[authclient.AuthError]

	// The session with the server, once it's connected, and the error of
	// the last connection, or of the session, when it ended, which are held
	// while it's connected, and disconnected
	mu      sync.Mutex
	session *sdkmcp.ClientSession
	err     error
	dialing *attempt // The connection which is being made, or nil

	// Cancels the context of the session, which its transport, such as
	// SSE's stream, lasts as long as, once it's disconnected, or it ends
	cancel context.CancelFunc
}

///////////////////////////////////////////////////////////////////////////////
// LIFECYCLE

// New returns a client of the MCP server at the URL, such as
// https://mcp.example.com/mcp, or one which ends /sse, of a server with the
// SSE transport, with the options, such as its name, and version, which the
// server is told, with WithName, and go-client's, with WithClientOpts. It
// isn't connected, until Connect is called. With WithTransport, it's
// connected with the transport, and the URL is any which names the server,
// such as memory://weatherapi. Returns ErrBadParameter when the URL isn't
// an http, or https, URL with a host, or, with a transport, has no scheme.
func New(endpoint string, opts ...Opt) (*Client, error) {
	// Apply the options
	var o opt
	if err := o.apply(opts); err != nil {
		return nil, err
	}

	// Check the URL
	u, err := url.Parse(strings.TrimSpace(endpoint))
	if err != nil {
		return nil, llm.ErrBadParameter.Withf("url %q: %v", endpoint, err)
	} else if o.transport != nil {
		if u.Scheme == "" {
			return nil, llm.ErrBadParameter.Withf("url %q has no scheme", endpoint)
		}
		return &Client{
			endpoint:       u.String(),
			implementation: sdkmcp.Implementation{Name: o.name, Version: o.version},
			change:         o.change,
			toolsChanged:   o.toolsChanged,
			transport:      o.transport,
		}, nil
	} else if u.Scheme != "http" && u.Scheme != "https" {
		return nil, llm.ErrBadParameter.Withf("url %q isn't http, or https", endpoint)
	} else if u.Hostname() == "" {
		return nil, llm.ErrBadParameter.Withf("url %q has no host", endpoint)
	}

	// Create the client, for the server, with go-client's options, and its
	// endpoint last, so an option can't change it, as the SDK's requests are
	// to the URL
	httpClient, err := authclient.New(u.String(), o.clientopts...)
	if err != nil {
		return nil, err
	}
	c := &Client{
		Client:         httpClient,
		endpoint:       u.String(),
		implementation: sdkmcp.Implementation{Name: o.name, Version: o.version},
		change:         o.change,
		toolsChanged:   o.toolsChanged,
		tokens:         o.tokens,
	}
	if o.required != nil && o.tokens == nil {
		c.required.Store(o.required)
	}
	return c, nil
}

///////////////////////////////////////////////////////////////////////////////
// PUBLIC METHODS

// Endpoint returns the URL of the server
func (c *Client) Endpoint() string {
	return c.endpoint
}
