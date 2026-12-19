package client

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	// Packages
	jsonrpc "github.com/modelcontextprotocol/go-sdk/jsonrpc"
	sdkmcp "github.com/modelcontextprotocol/go-sdk/mcp"
	authclient "github.com/mutablelogic/go-auth/auth/httpclient"
	llm "github.com/mutablelogic/go-llm"
)

///////////////////////////////////////////////////////////////////////////////
// TYPES

// attempt is a connection which is being made, which those which wait for
// it are told the error of, once it's done, and which is cancelled, as the
// client is disconnected
type attempt struct {
	done   chan struct{}
	err    error
	cancel context.CancelFunc
}

///////////////////////////////////////////////////////////////////////////////
// GLOBALS

// keepAlive is how often a connected server is pinged, so a session whose
// server has gone is closed, once keepAliveFailures pings in a row get no
// reply. The SDK's own keep-alive isn't used, as it closes a session whose
// server replies to a ping with something it can't decode, such as [],
// rather than {}, which some servers do.
var (
	keepAlive         = 30 * time.Second
	keepAliveFailures = 3
)

///////////////////////////////////////////////////////////////////////////////
// PUBLIC METHODS

// Connect connects to the server, with the streamable HTTP transport, or
// with SSE, when the server hasn't it, and returns once the session is
// initialized, or at once, when it's connected. The context is the
// connection's, as it's made, rather than the session's, which has its
// own, so it lasts until it's disconnected, or the server closes it, as
// SSE's stream lasts as long as the context it's connected with. It's
// connected without the client's lock held, so its status can be asked for
// as it is, and once at a time: a Connect as it's being connected waits for
// it, and returns as it does, or as its own context is cancelled. Returns
// ErrServiceUnavailable when it can't be connected, with each transport's
// error, or the context's error, when it's cancelled, or disconnected, as
// it's connected.
func (c *Client) Connect(ctx context.Context) error {
	c.mu.Lock()
	if c.session != nil {
		c.mu.Unlock()
		return nil
	} else if a := c.dialing; a != nil {
		// Wait for the connection which is being made
		c.mu.Unlock()
		select {
		case <-a.done:
			return a.err
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	dialCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	a := &attempt{done: make(chan struct{}), cancel: cancel}
	c.dialing = a
	c.mu.Unlock()

	// Connect, without the lock held, and say it's connected, once it is
	server, err := c.connect(dialCtx, a)
	if server != nil && c.change != nil {
		c.change(server, nil)
	}
	return err
}

// connect tries each transport, in turn, unless the caller gives up, or it's
// disconnected, and keeps the session, when it's still the attempt which is
// being made, and returns the server, as it said, or the error, which those
// waiting for it are given
func (c *Client) connect(ctx context.Context, a *attempt) (*sdkmcp.Implementation, error) {
	c.challenge.Store(nil)
	c.refused.Store(nil)
	if required := c.required.Load(); required != nil {
		// A call needed it to be authorized, so it isn't connected again
		// without a token, which another client of the server has
		c.challenge.Store(required)
		return nil, c.failed(a, llm.ErrServiceUnavailable.Withf("%s needs to be authorized: %w", c.endpoint, required), true)
	}
	var transports []sdkmcp.Transport
	if c.transport != nil {
		transport, err := c.transport(ctx)
		if err != nil && ctx.Err() != nil {
			// The caller gave up, or it was disconnected, which says nothing
			// of the server
			return nil, c.failed(a, ctx.Err(), false)
		} else if err != nil {
			return nil, c.failed(a, llm.ErrServiceUnavailable.Withf("%s can't be connected to: %w", c.endpoint, err), true)
		}
		transports = []sdkmcp.Transport{transport}
	} else {
		transports = c.transports()
	}
	var errs []error
	for _, transport := range transports {
		session, cancel, err := c.dial(ctx, transport)
		if err == nil {
			return c.keep(a, session, cancel)
		} else if ctx.Err() != nil {
			// The caller gave up, or it was disconnected, which says nothing
			// of the server
			return nil, c.failed(a, ctx.Err(), false)
		}
		errs = append(errs, err)
	}
	// A server which said it isn't authorized needs to be, which its
	// challenge, which the error wraps, says how
	if challenge := c.challenge.Load(); challenge != nil {
		return nil, c.failed(a, llm.ErrServiceUnavailable.Withf("%s needs to be authorized: %w", c.endpoint, challenge), true)
	}
	return nil, c.failed(a, llm.ErrServiceUnavailable.Withf("%s can't be connected to: %w", c.endpoint, errors.Join(errs...)), true)
}

// keep keeps the session, when the attempt is still the one which is
// being made, and returns the server, as it said, or closes it, when it was
// disconnected, as it was connected
func (c *Client) keep(a *attempt, session *sdkmcp.ClientSession, cancel context.CancelFunc) (*sdkmcp.Implementation, error) {
	c.mu.Lock()
	if c.dialing != a {
		c.mu.Unlock()
		_ = session.Close()
		cancel()
		a.finish(llm.ErrServiceUnavailable.Withf("%s was disconnected, as it was connected", c.endpoint))
		return nil, a.err
	}
	c.session, c.err, c.cancel, c.dialing = session, nil, cancel, nil
	c.mu.Unlock()
	a.finish(nil)
	go c.wait(session)
	// The interval is read as the session is connected, rather than by the
	// goroutine, so a change to it, such as a test's, isn't a race
	go c.keepAlive(session, keepAlive)
	server := &sdkmcp.Implementation{}
	if result := session.InitializeResult(); result != nil && result.ServerInfo != nil {
		server = result.ServerInfo
	}
	return server, nil
}

// failed ends the attempt, with the error, which is kept, as why it can't
// be connected, when it's said to be, and it's still the attempt which is
// being made, and returns it
func (c *Client) failed(a *attempt, err error, keep bool) error {
	c.mu.Lock()
	if c.dialing == a {
		c.dialing = nil
		if keep {
			c.err = err
		}
	}
	c.mu.Unlock()
	a.finish(err)
	return err
}

// Disconnect closes the session, when it's connected, or does nothing when
// it isn't
func (c *Client) Disconnect() error {
	c.mu.Lock()
	session, cancel := c.session, c.cancel
	c.session, c.err, c.cancel = nil, nil, nil
	if a := c.dialing; a != nil {
		// The connection which is being made is given up on, and closed,
		// should it be connected
		c.dialing = nil
		a.cancel()
	}
	c.mu.Unlock()
	if session == nil {
		return nil
	}
	err := session.Close()
	cancel()
	if c.change != nil {
		c.change(nil, nil)
	}
	return err
}

// Connected returns true when the client has a session with the server,
// which it hasn't once it's disconnected, or the server closes it
func (c *Client) Connected() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.session != nil
}

// Status returns the server's name, and version, as it said when it was
// connected, or nil when it isn't, and the error of the last connection,
// or of the session, when the server closed it, or nil
func (c *Client) Status() (*sdkmcp.Implementation, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.session == nil {
		return nil, c.err
	}
	if result := c.session.InitializeResult(); result != nil && result.ServerInfo != nil {
		return result.ServerInfo, nil
	}
	return &sdkmcp.Implementation{}, nil
}

///////////////////////////////////////////////////////////////////////////////
// PRIVATE METHODS

// dial connects to the server with the transport, with a context of the
// session's own, which lasts until it's cancelled, as it's disconnected,
// or it ends, and returns as soon as the context is cancelled, so the
// caller can give up, rather than waiting for the attempt to end, which is
// then closed, once it does. Returns the session, and the function which
// cancels its context.
func (c *Client) dial(ctx context.Context, transport sdkmcp.Transport) (*sdkmcp.ClientSession, context.CancelFunc, error) {
	sessionCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	// The server's resources which change are sent to the watches of them,
	// and its tools, and prompts, which do are said
	opts := &sdkmcp.ClientOptions{
		ResourceUpdatedHandler: func(_ context.Context, req *sdkmcp.ResourceUpdatedNotificationRequest) {
			if req.Params != nil && req.Params.URI != "" {
				c.resources.changed(req.Params.URI)
			}
		},
		ResourceListChangedHandler: func(context.Context, *sdkmcp.ResourceListChangedRequest) {
			c.resources.changed("")
		},
	}
	if fn := c.toolsChanged; fn != nil {
		opts.ToolListChangedHandler = func(context.Context, *sdkmcp.ToolListChangedRequest) { fn() }
		opts.PromptListChangedHandler = func(context.Context, *sdkmcp.PromptListChangedRequest) { fn() }
	}
	type result struct {
		session *sdkmcp.ClientSession
		err     error
	}
	done := make(chan result, 1)
	go func() {
		client := sdkmcp.NewClient(&c.implementation, opts)
		client.AddReceivingMiddleware(c.subscriptions.acknowledged)
		session, err := client.Connect(sessionCtx, transport, nil)
		done <- result{session, err}
	}()
	select {
	case r := <-done:
		if r.err != nil {
			cancel()
			return nil, nil, r.err
		}
		return r.session, cancel, nil
	case <-ctx.Done():
		// The caller gave up, so the attempt is ended, and closed, when it
		// was connected after all
		cancel()
		go func() {
			if r := <-done; r.session != nil {
				_ = r.session.Close()
			}
		}()
		return nil, nil, ctx.Err()
	}
}

// keepAlive pings the server, every interval, until the session ends, and
// closes it, once keepAliveFailures pings in a row get no reply, so it's
// connected again. A server which replies, even with an error, or with
// what can't be decoded, is there.
func (c *Client) keepAlive(session *sdkmcp.ClientSession, interval time.Duration) {
	ended := make(chan struct{})
	go func() {
		_ = session.Wait()
		close(ended)
	}()
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for failures := 0; ; {
		select {
		case <-ended:
			return
		case <-ticker.C:
		}
		ctx, cancel := context.WithTimeout(context.Background(), interval/2)
		err := session.Ping(ctx, nil)
		cancel()
		if replied(err) {
			failures = 0
		} else if failures++; failures >= keepAliveFailures {
			c.mu.Lock()
			if c.session == session {
				c.err = llm.ErrServiceUnavailable.Withf("%s didn't reply to %d pings: %v", c.endpoint, failures, err)
			}
			c.mu.Unlock()
			_ = session.Close()
			return
		}
	}
}

// unauthorized ends the session, when the call's own request wasn't
// authorized, and the client has no token, so it's disconnected, with the
// server's challenge, which says it needs a person to sign in, and isn't
// connected again, without a token, or when its token can't be refreshed,
// so it's disconnected, and its connection says so, as its token can't be
// refreshed then either, unless it's no longer the session, such as once
// it's been disconnected. A server which doesn't authorize a call with a
// token, which can be refreshed, isn't disconnected. Returns the error,
// which says so, or the call's error, as it is.
func (c *Client) unauthorized(session *sdkmcp.ClientSession, call *call, err error) error {
	challenge := call.refused.Load()
	if c.tokens == nil {
		challenge = call.challenge.Load()
	}
	if err == nil || challenge == nil {
		return err
	}
	err = llm.ErrServiceUnavailable.Withf("%s needs to be authorized: %w", c.endpoint, challenge)
	c.mu.Lock()
	current := c.session == session
	if current {
		if c.tokens == nil {
			c.required.Store(challenge)
		}
		c.err = err
	}
	c.mu.Unlock()
	if current {
		_ = session.Close()
	}
	return err
}

// require keeps the challenge of a call of the session which wasn't
// authorized, as the client has no token, while it's still the session, so
// it isn't connected again without one, even when the session ends before
// the call returns, as the SDK can end it, once its request isn't
// authorized
func (c *Client) require(session *sdkmcp.ClientSession, challenge *authclient.AuthError) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.session == session {
		c.required.Store(challenge)
	}
}

// Required returns the challenge of a call which wasn't authorized, as the
// client has no token, which it isn't connected again without, or nil
func (c *Client) Required() *authclient.AuthError {
	return c.required.Load()
}

// replied returns true when the error of a ping is none, or says the server
// replied, with an error, such as one which doesn't know ping, or with what
// can't be decoded, such as [], rather than {}
func replied(err error) bool {
	var rpcErr *jsonrpc.Error
	var typeErr *json.UnmarshalTypeError
	var syntaxErr *json.SyntaxError
	return err == nil || errors.As(err, &rpcErr) || errors.As(err, &typeErr) || errors.As(err, &syntaxErr)
}

// wait waits for the session to end, such as when the server closes it, or
// its keep-alive fails, and forgets it, with why it ended, unless it's been
// replaced, or disconnected
func (c *Client) wait(session *sdkmcp.ClientSession) {
	err := session.Wait()
	c.mu.Lock()
	ended := c.session == session
	if ended {
		switch required, refused := c.required.Load(), c.refused.Load(); {
		case required != nil && authclient.AsAuthError(c.err) == nil:
			// A call wasn't authorized, without a token, which can end it
			// before the call returns
			err = llm.ErrServiceUnavailable.Withf("%s needs to be authorized: %w", c.endpoint, required)
		case refused != nil && authclient.AsAuthError(c.err) == nil:
			// Its token couldn't be refreshed, such as as a call's failed
			// request ended it, as SSE's can, before the call returned
			err = llm.ErrServiceUnavailable.Withf("%s needs to be authorized: %w", c.endpoint, refused)
		case c.err != nil:
			// Why, as the keep-alive closed it
			err = c.err
		case err == nil:
			err = llm.ErrServiceUnavailable.Withf("%s closed the session", c.endpoint)
		}
		c.cancel()
		c.session, c.err, c.cancel = nil, err, nil
	}
	c.mu.Unlock()
	c.subscriptions.forgetSession(session)
	if ended && c.change != nil {
		c.change(nil, err)
	}
}

// finish ends the attempt, with the error, or nil, once it's connected
func (a *attempt) finish(err error) {
	a.err = err
	close(a.done)
}

// Challenge returns the challenge of the server, as its last request
// wasn't authorized, such as as it was connected, which says how it's
// authorized, or nil
func (c *Client) Challenge() *authclient.AuthError {
	return c.challenge.Load()
}

// Authorized returns true when the client's requests are authorized, with
// a token
func (c *Client) Authorized() bool {
	return c.tokens != nil
}
