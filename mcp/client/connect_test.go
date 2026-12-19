package client

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	// Packages
	jsonrpc "github.com/modelcontextprotocol/go-sdk/jsonrpc"
	sdkmcp "github.com/modelcontextprotocol/go-sdk/mcp"
	goauth "github.com/mutablelogic/go-auth"
	authclient "github.com/mutablelogic/go-auth/auth/httpclient"
	client "github.com/mutablelogic/go-client"
	llm "github.com/mutablelogic/go-llm"
	test "github.com/mutablelogic/go-llm/mcp/test"
	assert "github.com/stretchr/testify/assert"
	require "github.com/stretchr/testify/require"
	oauth2 "golang.org/x/oauth2"
)

// setKeepAlive sets how often a server is pinged, until the test ends
func setKeepAlive(t *testing.T, value time.Duration) {
	t.Helper()
	before := keepAlive
	keepAlive = value
	t.Cleanup(func() { keepAlive = before })
}

func Test_Replied(t *testing.T) {
	// A ping which a server replies to, even with an error, or with what
	// can't be decoded, says it's there, but one which isn't replied to
	// doesn't
	var typeErr json.UnmarshalTypeError
	assert.True(t, replied(nil))
	assert.True(t, replied(fmt.Errorf("calling ping: %w", &typeErr)))
	assert.True(t, replied(fmt.Errorf("calling ping: %w", &jsonrpc.Error{Code: -32601, Message: "method not found"})))
	assert.False(t, replied(errors.New("connection refused")))
	assert.False(t, replied(context.DeadlineExceeded))
}

func Test_Connect(t *testing.T) {
	ctx := t.Context()

	for name, sse := range map[string]bool{"Streamable": false, "SSE": true} {
		t.Run(name, func(t *testing.T) {
			// A server is connected to, with its transport, and go-client's
			// options, and the session is initialized, and then closed
			var opts []test.Opt
			if sse {
				opts = append(opts, test.WithSSE())
			}
			server := test.NewServer(t, opts...)
			c, err := New(server.URL, WithName("test", "1.0"), WithClientOpts(client.OptHeader("X-Test", "yes")))
			require.NoError(t, err)
			assert.False(t, c.Connected())
			require.NoError(t, c.Connect(ctx))
			assert.True(t, c.Connected())
			info, err := c.Status()
			require.NoError(t, err)
			assert.Equal(t, test.Name, info.Name)
			assert.Equal(t, test.Version, info.Version)
			for _, header := range server.Headers() {
				assert.Equal(t, "yes", header.Get("X-Test"), "every request has go-client's headers")
			}

			// Connecting again keeps the session
			session := c.session
			require.NoError(t, c.Connect(ctx))
			assert.Same(t, session, c.session)

			// And it's disconnected, once, and can be connected again
			require.NoError(t, c.Disconnect())
			assert.False(t, c.Connected())
			info, err = c.Status()
			assert.Nil(t, info)
			assert.NoError(t, err)
			require.NoError(t, c.Disconnect())
			require.NoError(t, c.Connect(ctx))
			assert.True(t, c.Connected())
			require.NoError(t, c.Disconnect())
		})
	}

	t.Run("Unavailable", func(t *testing.T) {
		// A server which isn't one, or can't be reached, is unavailable
		notFound := httptest.NewServer(http.NotFoundHandler())
		t.Cleanup(notFound.Close)
		c, err := New(notFound.URL)
		require.NoError(t, err)
		assert.ErrorIs(t, c.Connect(ctx), llm.ErrServiceUnavailable)
		assert.False(t, c.Connected())
		_, err = c.Status()
		assert.ErrorIs(t, err, llm.ErrServiceUnavailable, "the status has why")

		// Unless the caller gave up
		cancelled, cancel := context.WithCancel(ctx)
		cancel()
		c, err = New(notFound.URL)
		require.NoError(t, err)
		assert.ErrorIs(t, c.Connect(cancelled), context.Canceled)
		_, err = c.Status()
		assert.NoError(t, err)

		// Including while its transport is made
		c, err = New("memory://test", WithTransport(func(ctx context.Context) (sdkmcp.Transport, error) {
			<-ctx.Done()
			return nil, ctx.Err()
		}))
		require.NoError(t, err)
		assert.ErrorIs(t, c.Connect(cancelled), context.Canceled)
		_, err = c.Status()
		assert.NoError(t, err)
	})

	t.Run("Context", func(t *testing.T) {
		// A session lasts after the context it was connected with is
		// cancelled, with either transport, as SSE's stream would otherwise
		// end with it
		for name, opts := range map[string][]test.Opt{"Streamable": nil, "SSE": {test.WithSSE()}} {
			t.Run(name, func(t *testing.T) {
				server := test.NewServer(t, opts...)
				c, err := New(server.URL)
				require.NoError(t, err)
				connectCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
				require.NoError(t, c.Connect(connectCtx))
				cancel()
				time.Sleep(100 * time.Millisecond)
				assert.True(t, c.Connected())
				require.NoError(t, c.Disconnect())
			})
		}
	})

	t.Run("KeepAlive", func(t *testing.T) {
		// A server which replies to pings, even with what can't be decoded,
		// such as [], stays connected
		setKeepAlive(t, 10*time.Millisecond)
		for name, opts := range map[string][]test.Opt{"Pong": nil, "Array": {test.WithPingResult("[]")}} {
			t.Run(name, func(t *testing.T) {
				server := test.NewServer(t, opts...)
				c, err := New(server.URL)
				require.NoError(t, err)
				require.NoError(t, c.Connect(ctx))
				time.Sleep(20 * keepAlive)
				assert.True(t, c.Connected())
				require.NoError(t, c.Disconnect())
			})
		}
	})

	t.Run("Closed", func(t *testing.T) {
		// A session which the server closes is forgotten
		server := test.NewServer(t, test.WithSSE())
		c, err := New(server.URL)
		require.NoError(t, err)
		require.NoError(t, c.Connect(ctx))
		server.CloseClientConnections()
		server.Close()
		require.Eventually(t, func() bool { return !c.Connected() }, 5*time.Second, 10*time.Millisecond)
		_, err = c.Status()
		assert.Error(t, err, "the status has why it ended")
	})
}

func Test_ConnectUnlocked(t *testing.T) {
	// A server which doesn't reply, as it's connected, doesn't keep the
	// client's status from being asked for, nor another Connect from giving
	// up, as its own context ends, and it's given up on, as it's
	// disconnected
	release := make(chan struct{})
	hung := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-release:
		case <-r.Context().Done():
		}
	}))
	t.Cleanup(func() {
		close(release)
		hung.Close()
	})
	c, err := New(hung.URL)
	require.NoError(t, err)
	first := make(chan error, 1)
	go func() { first <- c.Connect(context.Background()) }()
	time.Sleep(50 * time.Millisecond)

	start := time.Now()
	assert.False(t, c.Connected())
	_, err = c.Status()
	assert.NoError(t, err)
	assert.Less(t, time.Since(start), 50*time.Millisecond, "the status isn't kept waiting")

	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	assert.ErrorIs(t, c.Connect(ctx), context.DeadlineExceeded, "another Connect gives up, as its context ends")

	require.NoError(t, c.Disconnect())
	select {
	case err := <-first:
		assert.Error(t, err, "the connection is given up on, as it's disconnected")
	case <-time.After(2 * time.Second):
		t.Fatal("the connection wasn't given up on")
	}
	assert.False(t, c.Connected())
}

func Test_Unauthorized(t *testing.T) {
	ctx := t.Context()

	for name, sse := range map[string]bool{"Streamable": false, "SSE": true} {
		t.Run(name, func(t *testing.T) {
			opts := []test.Opt{test.WithCallAuth()}
			if sse {
				opts = append(opts, test.WithSSE())
			}
			server := test.NewServer(t, opts...)
			sdkmcp.AddTool(server.MCP, &sdkmcp.Tool{Name: "echo", Description: "Echo"}, func(context.Context, *sdkmcp.CallToolRequest, struct{}) (*sdkmcp.CallToolResult, any, error) {
				return &sdkmcp.CallToolResult{}, nil, nil
			})
			c, err := New(server.URL, WithName("test", "1.0"))
			require.NoError(t, err)
			require.NoError(t, c.Connect(ctx))

			// A call which fails, but not as it wasn't authorized, such as
			// one which is cancelled, isn't one which needs it to be, even
			// with another request's challenge
			c.challenge.Store(&authclient.AuthError{Scheme: "Bearer"})
			cancelled, cancel := context.WithCancel(ctx)
			cancel()
			_, err = c.CallTool(cancelled, "echo", nil)
			require.Error(t, err)
			assert.Nil(t, c.Required())
			assert.True(t, c.Connected(), "it's connected, still")

			// A call which wasn't authorized needs it to be, so it's
			// disconnected, and isn't connected again, without a token
			_, err = c.CallTool(ctx, "echo", nil)
			require.Error(t, err)
			assert.Contains(t, err.Error(), "needs to be authorized")
			assert.NotNil(t, c.Required())
			require.Eventually(t, func() bool { return !c.Connected() }, 5*time.Second, 5*time.Millisecond)
			err = c.Connect(ctx)
			require.Error(t, err)
			assert.NotNil(t, authclient.AsAuthError(err), "it says how it's authorized")
		})
	}
}

func Test_UnrefreshableToken(t *testing.T) {
	ctx := t.Context()

	for name, sse := range map[string]bool{"Streamable": false, "SSE": true} {
		t.Run(name, func(t *testing.T) {
			var opts []test.Opt
			if sse {
				opts = append(opts, test.WithSSE())
			}
			server := test.NewServer(t, opts...)
			sdkmcp.AddTool(server.MCP, &sdkmcp.Tool{Name: "echo", Description: "Echo"}, func(context.Context, *sdkmcp.CallToolRequest, struct{}) (*sdkmcp.CallToolResult, any, error) {
				return &sdkmcp.CallToolResult{}, nil, nil
			})

			// A token which expires, and has no refresh token, as Google's
			// can, as go-auth's refresher says
			var expired atomic.Bool
			tokens := tokenFunc(func() (*oauth2.Token, error) {
				if expired.Load() {
					return nil, goauth.ErrBadParameter.With("the token has expired, and can't be refreshed")
				}
				return &oauth2.Token{AccessToken: "token", TokenType: "Bearer"}, nil
			})
			c, err := New(server.URL, WithName("test", "1.0"), WithTokenSource(tokens))
			require.NoError(t, err)
			require.NoError(t, c.Connect(ctx))
			_, err = c.CallTool(ctx, "echo", nil)
			require.NoError(t, err)
			assert.Nil(t, c.Required())

			// Once it's expired, a call needs it to be signed in to again,
			// so it's disconnected, and says so, even over SSE, whose call's
			// failed request can end the session first, and isn't connected
			// again
			expired.Store(true)
			_, err = c.CallTool(ctx, "echo", nil)
			require.Error(t, err)
			assert.Contains(t, err.Error(), "needs to be authorized")
			require.Eventually(t, func() bool {
				server, err := c.Status()
				return server == nil && authclient.AsAuthError(err) != nil
			}, 5*time.Second, 5*time.Millisecond, "its session's end says it needs to be signed in to")
			err = c.Connect(ctx)
			require.Error(t, err)
			assert.NotNil(t, authclient.AsAuthError(err), "it says how it's authorized")
			assert.False(t, c.Connected())
		})
	}
}

func Test_UnauthorizedWithToken(t *testing.T) {
	ctx := t.Context()

	// A call which isn't authorized, with a token, which can be refreshed,
	// such as one which the server stopped accepting before it expired,
	// doesn't need it to be signed in to, so it's connected again, as the
	// token is refreshed, once it expires
	server := test.NewServer(t, test.WithCallAuth())
	sdkmcp.AddTool(server.MCP, &sdkmcp.Tool{Name: "echo", Description: "Echo"}, func(context.Context, *sdkmcp.CallToolRequest, struct{}) (*sdkmcp.CallToolResult, any, error) {
		return &sdkmcp.CallToolResult{}, nil, nil
	})
	tokens := tokenFunc(func() (*oauth2.Token, error) {
		return &oauth2.Token{AccessToken: "unknown", TokenType: "Bearer"}, nil
	})
	c, err := New(server.URL, WithName("test", "1.0"), WithTokenSource(tokens))
	require.NoError(t, err)
	require.NoError(t, c.Connect(ctx))
	_, err = c.CallTool(ctx, "echo", nil)
	require.Error(t, err)
	assert.NotContains(t, err.Error(), "needs to be authorized")
	assert.Nil(t, c.Required())
	require.Eventually(t, func() bool { return c.Connect(ctx) == nil && c.Connected() }, 5*time.Second, 10*time.Millisecond)
}
