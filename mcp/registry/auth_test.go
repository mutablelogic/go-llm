package registry_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"os"
	"sync"
	"testing"
	"time"

	// Packages
	sdkmcp "github.com/modelcontextprotocol/go-sdk/mcp"
	goauth "github.com/mutablelogic/go-auth"
	llm "github.com/mutablelogic/go-llm"
	registry "github.com/mutablelogic/go-llm/mcp/registry"
	schema "github.com/mutablelogic/go-llm/mcp/schema"
	test "github.com/mutablelogic/go-llm/mcp/test"
	toolkit "github.com/mutablelogic/go-llm/toolkit"
	broadcaster "github.com/mutablelogic/go-server/broadcaster"
	eventschema "github.com/mutablelogic/go-server/broadcaster/schema"
	assert "github.com/stretchr/testify/assert"
	require "github.com/stretchr/testify/require"
)

func Test_Authorize(t *testing.T) {
	setInterval(t, &registry.RetryInterval, time.Hour)
	setInterval(t, &registry.ConnectJitter, 10*time.Millisecond)
	ctx := t.Context()
	server := test.NewServer(t, test.WithAuth())
	sdkmcp.AddTool(server.MCP, &sdkmcp.Tool{Name: "echo", Description: "Echo"}, func(context.Context, *sdkmcp.CallToolRequest, struct{}) (*sdkmcp.CallToolResult, any, error) {
		return &sdkmcp.CallToolResult{}, nil, nil
	})
	b := broadcaster.New()
	ch := watch(t, b)
	tk, err := toolkit.New(ctx)
	require.NoError(t, err)
	credentials := newSecrets(nil)
	r, err := registry.New(registry.WithToolkit(tk), registry.WithBroadcaster(b), registry.WithCredentialsProvider(credentials), registry.WithName("test", "1.0"))
	require.NoError(t, err)
	run(t, r)

	// A connector whose server needs to be authorized says so, and its
	// event does
	_, err = r.CreateConnector(ctx, connector("secure", server.URL))
	require.NoError(t, err)
	require.Eventually(t, func() bool { return status(t, r, "secure").Auth == schema.AuthRequired }, 5*time.Second, 5*time.Millisecond)
	assert.False(t, status(t, r, "secure").Connected)
	var required bool
	for _, event := range published(ch) {
		var data schema.ConnectorEvent
		if event.Action == eventschema.ChangeUpdate && event.Row == "secure" && json.Unmarshal(event.Data, &data) == nil && data.Auth == schema.AuthRequired {
			required = true
		}
	}
	assert.True(t, required, "its event says it needs to be authorized")

	// It's authorized, at the URL, as a person would, and its callback
	// connects it, with its token
	callback := "http://localhost:8084/api" + registry.CallbackPath
	authorizeURL, err := r.Authorize(ctx, "secure", callback)
	require.NoError(t, err)
	u, err := url.Parse(authorizeURL)
	require.NoError(t, err)
	assert.Equal(t, "S256", u.Query().Get("code_challenge_method"))
	assert.Equal(t, server.URL, u.Query().Get("resource"))
	assert.Equal(t, "offline", u.Query().Get("access_type"), "a refresh token is asked for, as Google needs")
	assert.Empty(t, u.Query().Get("prompt"), "it's asked for consent only by its template")
	redirect, err := server.Approve(authorizeURL)
	require.NoError(t, err)
	to, err := url.Parse(redirect)
	require.NoError(t, err)
	assert.Equal(t, "/api"+registry.CallbackPath, to.Path)
	connected, err := r.Callback(ctx, to.Query().Get("state"), to.Query().Get("code"), "")
	require.NoError(t, err)
	assert.Equal(t, "secure", connected.Name)
	require.Eventually(t, func() bool { return status(t, r, "secure").Connected }, 5*time.Second, 5*time.Millisecond)
	assert.Equal(t, schema.AuthAuthorized, status(t, r, "secure").Auth)
	require.Eventually(t, func() bool { return toolCount(t, tk, "secure") == 1 }, 5*time.Second, 5*time.Millisecond)
	credential, err := credentials.credential(t, "secure")
	require.NoError(t, err)
	assert.NotEmpty(t, credential.ClientID)
	assert.Equal(t, []string{callback}, credential.RedirectURIs)
	require.NotNil(t, credential.Token)
	assert.NotEmpty(t, credential.Token.RefreshToken)

	// A state which isn't waited for, or once it's been used, isn't
	_, err = r.Callback(ctx, to.Query().Get("state"), to.Query().Get("code"), "")
	assert.ErrorIs(t, err, llm.ErrNotFound)
	authorizeURL, err = r.Authorize(ctx, "secure", callback)
	require.NoError(t, err)
	state := mustQuery(t, authorizeURL, "state")
	_, err = r.Callback(ctx, state, "", "access_denied")
	assert.ErrorIs(t, err, llm.ErrBadParameter, "the authorization server said why it wasn't")
	_, err = r.Authorize(ctx, "secure", "not a url")
	assert.ErrorIs(t, err, llm.ErrBadParameter)
	_, err = r.Authorize(ctx, "missing", callback)
	assert.ErrorIs(t, err, llm.ErrNotFound)

	// And it's authorized from another place, with another callback, as
	// well, which is registered
	other := "https://llm.example.ts.net/api" + registry.CallbackPath
	authorizeURL, err = r.Authorize(ctx, "secure", other)
	require.NoError(t, err)
	_, err = server.Approve(authorizeURL)
	require.NoError(t, err)

	// Once it's deleted, its credential is
	_, err = r.DeleteConnector(ctx, "secure")
	require.NoError(t, err)
	_, err = credentials.credential(t, "secure")
	assert.ErrorIs(t, err, goauth.ErrNotFound)
}

func Test_AuthorizeCalls(t *testing.T) {
	// A server which lists its tools to anyone, but whose calls need a
	// token, as Google's do, is connected to, without one, until a call
	// isn't authorized, when it needs to be signed in to, and isn't
	// connected again, until it is
	setInterval(t, &registry.RetryInterval, 20*time.Millisecond)
	setInterval(t, &registry.ConnectJitter, 10*time.Millisecond)
	ctx := t.Context()
	server := test.NewServer(t, test.WithCallAuth())
	sdkmcp.AddTool(server.MCP, &sdkmcp.Tool{Name: "echo", Description: "Echo"}, func(context.Context, *sdkmcp.CallToolRequest, struct{}) (*sdkmcp.CallToolResult, any, error) {
		return &sdkmcp.CallToolResult{Content: []sdkmcp.Content{&sdkmcp.TextContent{Text: "echoed"}}}, nil, nil
	})
	tk, err := toolkit.New(ctx)
	require.NoError(t, err)
	credentials := newSecrets(nil)
	b := broadcaster.New()
	ch := watch(t, b)
	r, err := registry.New(registry.WithToolkit(tk), registry.WithBroadcaster(b), registry.WithCredentialsProvider(credentials), registry.WithName("test", "1.0"))
	require.NoError(t, err)
	run(t, r)

	_, err = r.CreateConnector(ctx, connector("calendar", server.URL))
	require.NoError(t, err)
	require.Eventually(t, func() bool { return toolCount(t, tk, "calendar") == 1 }, 5*time.Second, 5*time.Millisecond)
	assert.Empty(t, status(t, r, "calendar").Auth)

	// Its call isn't authorized, which says so, and it needs to be signed
	// in to, with its tools cleared
	_, err = tk.CallTool(ctx, "calendar:echo", nil)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "needs to be authorized")
	require.Eventually(t, func() bool {
		s := status(t, r, "calendar")
		return !s.Connected && s.Auth == schema.AuthRequired && toolCount(t, tk, "calendar") == 0
	}, 5*time.Second, 5*time.Millisecond)
	require.Eventually(t, func() bool {
		for _, event := range published(ch) {
			var data schema.ConnectorEvent
			if event.Action == eventschema.ChangeUpdate && event.Row == "calendar" && json.Unmarshal(event.Data, &data) == nil && data.Auth == schema.AuthRequired {
				return true
			}
		}
		return false
	}, 5*time.Second, 5*time.Millisecond, "its event says it needs to be signed in to")
	time.Sleep(100 * time.Millisecond)
	assert.False(t, status(t, r, "calendar").Connected, "it isn't connected again, without a token")

	// Nor once its patterns change, so its client is replaced
	_, err = r.UpdateConnector(ctx, "calendar", schema.ConnectorMeta{URL: server.URL, Include: []string{"echo"}})
	require.NoError(t, err)
	time.Sleep(100 * time.Millisecond)
	assert.False(t, status(t, r, "calendar").Connected, "its replacement isn't connected, without a token")
	assert.Equal(t, schema.AuthRequired, status(t, r, "calendar").Auth)

	// It's signed in to, with the server's own metadata, as its call's is
	// of another resource, and its calls are then authorized
	authorizeURL, err := r.Authorize(ctx, "calendar", "http://localhost:8084/api"+registry.CallbackPath)
	require.NoError(t, err)
	assert.Equal(t, server.URL, mustQuery(t, authorizeURL, "resource"))
	redirect, err := server.Approve(authorizeURL)
	require.NoError(t, err)
	_, err = r.Callback(ctx, mustQuery(t, redirect, "state"), mustQuery(t, redirect, "code"), "")
	require.NoError(t, err)
	require.Eventually(t, func() bool { return toolCount(t, tk, "calendar") == 1 }, 5*time.Second, 5*time.Millisecond)
	assert.Equal(t, schema.AuthAuthorized, status(t, r, "calendar").Auth)
	_, err = tk.CallTool(ctx, "calendar:echo", nil)
	require.NoError(t, err)
}

func Test_AuthorizeTemplate(t *testing.T) {
	// A server whose template says its tools need a person to sign in,
	// though it lists them to anyone, as Google's do, needs to be signed in
	// to as it's added, rather than once a call fails
	setInterval(t, &registry.RetryInterval, 20*time.Millisecond)
	setInterval(t, &registry.ConnectJitter, 10*time.Millisecond)
	ctx := t.Context()
	server := test.NewServer(t, test.WithCallAuth())
	sdkmcp.AddTool(server.MCP, &sdkmcp.Tool{Name: "echo", Description: "Echo"}, func(context.Context, *sdkmcp.CallToolRequest, struct{}) (*sdkmcp.CallToolResult, any, error) {
		return &sdkmcp.CallToolResult{}, nil, nil
	})
	tk, err := toolkit.New(ctx)
	require.NoError(t, err)
	b := broadcaster.New()
	ch := watch(t, b)
	r, err := registry.New(registry.WithToolkit(tk), registry.WithBroadcaster(b), registry.WithCredentialsProvider(newSecrets(map[string]string{"OTHER_CLIENT_ID": "other"})), registry.WithName("test", "1.0"), registry.WithTemplates(schema.ConnectorTemplate{Name: "Calendar", URL: server.URL, SignIn: true}))
	require.NoError(t, err)
	run(t, r)

	// One with another client, such as one added by hand, without the
	// template's, is connected, and asks once a call fails
	other := connector("other", server.URL)
	other.ClientIDCredential = "OTHER_CLIENT_ID"
	_, err = r.CreateConnector(ctx, other)
	require.NoError(t, err)
	require.Eventually(t, func() bool { return toolCount(t, tk, "other") == 1 }, 5*time.Second, 5*time.Millisecond)

	_, err = r.CreateConnector(ctx, connector("calendar", server.URL))
	require.NoError(t, err)
	require.Eventually(t, func() bool {
		s := status(t, r, "calendar")
		return !s.Connected && s.Auth == schema.AuthRequired
	}, 5*time.Second, 5*time.Millisecond)
	require.Eventually(t, func() bool {
		for _, event := range published(ch) {
			var data schema.ConnectorEvent
			if event.Action == eventschema.ChangeUpdate && event.Row == "calendar" && json.Unmarshal(event.Data, &data) == nil && data.Auth == schema.AuthRequired {
				return true
			}
		}
		return false
	}, 5*time.Second, 5*time.Millisecond, "its event says it needs to be signed in to")
	time.Sleep(100 * time.Millisecond)
	assert.False(t, status(t, r, "calendar").Connected, "it isn't connected, until it's signed in to")
	assert.Zero(t, toolCount(t, tk, "calendar"))

	// It's signed in to, with the server's own metadata, and connected
	authorizeURL, err := r.Authorize(ctx, "calendar", "http://localhost:8084/api"+registry.CallbackPath)
	require.NoError(t, err)
	assert.Equal(t, server.URL, mustQuery(t, authorizeURL, "resource"))
	redirect, err := server.Approve(authorizeURL)
	require.NoError(t, err)
	_, err = r.Callback(ctx, mustQuery(t, redirect, "state"), mustQuery(t, redirect, "code"), "")
	require.NoError(t, err)
	require.Eventually(t, func() bool { return toolCount(t, tk, "calendar") == 1 }, 5*time.Second, 5*time.Millisecond)
	assert.Equal(t, schema.AuthAuthorized, status(t, r, "calendar").Auth)
	_, err = tk.CallTool(ctx, "calendar:echo", nil)
	require.NoError(t, err)
}

func Test_AuthorizeExpired(t *testing.T) {
	// A token which can't be refreshed, as it has no refresh token, as
	// Google's can, needs it to be signed in to again, once it expires,
	// as a call says, rather than its calls failing
	// It isn't connected again, by a retry, so its disconnection says it
	// needs to be signed in to
	setInterval(t, &registry.RetryInterval, time.Hour)
	setInterval(t, &registry.ConnectJitter, 10*time.Millisecond)
	ctx := t.Context()
	// It's valid for two seconds, as oauth2 has a token expire ten
	// seconds early
	server := test.NewServer(t, test.WithCallAuth(), test.WithoutRefreshTokens(), test.WithTokenLifetime(12))
	sdkmcp.AddTool(server.MCP, &sdkmcp.Tool{Name: "echo", Description: "Echo"}, func(context.Context, *sdkmcp.CallToolRequest, struct{}) (*sdkmcp.CallToolResult, any, error) {
		return &sdkmcp.CallToolResult{}, nil, nil
	})
	tk, err := toolkit.New(ctx)
	require.NoError(t, err)
	credentials := newSecrets(nil)
	b := broadcaster.New()
	ch := watch(t, b)
	r, err := registry.New(registry.WithToolkit(tk), registry.WithBroadcaster(b), registry.WithCredentialsProvider(credentials), registry.WithName("test", "1.0"))
	require.NoError(t, err)
	run(t, r)

	signIn := func() string {
		t.Helper()
		authorizeURL, err := r.Authorize(ctx, "secure", "http://localhost:8084/api"+registry.CallbackPath)
		require.NoError(t, err)
		redirect, err := server.Approve(authorizeURL)
		require.NoError(t, err)
		_, err = r.Callback(ctx, mustQuery(t, redirect, "state"), mustQuery(t, redirect, "code"), "")
		require.NoError(t, err)
		require.Eventually(t, func() bool { return toolCount(t, tk, "secure") == 1 }, 5*time.Second, 5*time.Millisecond)
		return authorizeURL
	}
	_, err = r.CreateConnector(ctx, connector("secure", server.URL))
	require.NoError(t, err)
	signIn()
	credential, err := credentials.credential(t, "secure")
	require.NoError(t, err)
	require.Empty(t, credential.Token.RefreshToken)
	_, err = tk.CallTool(ctx, "secure:echo", nil)
	require.NoError(t, err)

	// Once it's expired, its call needs it to be signed in to, and it's
	// disconnected, with its tools cleared, and isn't connected again
	require.Eventually(t, func() bool { return !credential.Token.Valid() }, 5*time.Second, 10*time.Millisecond)
	_, err = tk.CallTool(ctx, "secure:echo", nil)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "needs to be authorized")
	require.Eventually(t, func() bool {
		s := status(t, r, "secure")
		return !s.Connected && s.Auth == schema.AuthRequired && toolCount(t, tk, "secure") == 0
	}, 5*time.Second, 5*time.Millisecond)
	require.Eventually(t, func() bool {
		for _, event := range published(ch) {
			var data schema.ConnectorEvent
			if event.Action == eventschema.ChangeUpdate && event.Row == "secure" && json.Unmarshal(event.Data, &data) == nil && data.Auth == schema.AuthRequired {
				return true
			}
		}
		return false
	}, 5*time.Second, 5*time.Millisecond, "its event says it needs to be signed in to")
	time.Sleep(100 * time.Millisecond)
	assert.False(t, status(t, r, "secure").Connected, "it isn't connected again, until it's signed in to")

	// It's signed in to again, with the scopes it was granted, which its
	// server doesn't list, and its calls are authorized
	credential.Scopes = []string{"tasks"}
	data, err := json.Marshal(credential)
	require.NoError(t, err)
	credentials.put(registry.CredentialKey("secure"), string(data))
	assert.Equal(t, "tasks", mustQuery(t, signIn(), "scope"))
	_, err = tk.CallTool(ctx, "secure:echo", nil)
	require.NoError(t, err)
}

func Test_AuthorizeTemplateParams(t *testing.T) {
	// A connector signed in to with its template's client is asked for its
	// template's parameters, such as Google's prompt=consent, but one with
	// another client isn't
	setInterval(t, &registry.RetryInterval, time.Hour)
	setInterval(t, &registry.ConnectJitter, 10*time.Millisecond)
	ctx := t.Context()
	server := test.NewServer(t, test.WithAuth())
	tk, err := toolkit.New(ctx)
	require.NoError(t, err)
	r, err := registry.New(registry.WithToolkit(tk), registry.WithCredentialsProvider(newSecrets(map[string]string{"OTHER_CLIENT_ID": "other"})), registry.WithName("test", "1.0"), registry.WithTemplates(schema.ConnectorTemplate{Name: "Calendar", URL: server.URL, AuthParams: map[string]string{"prompt": "consent"}}))
	require.NoError(t, err)
	run(t, r)

	_, err = r.CreateConnector(ctx, connector("calendar", server.URL))
	require.NoError(t, err)
	authorizeURL, err := r.Authorize(ctx, "calendar", "http://localhost:8084/api"+registry.CallbackPath)
	require.NoError(t, err)
	assert.Equal(t, "consent", mustQuery(t, authorizeURL, "prompt"))

	other := connector("other", server.URL)
	other.ClientIDCredential = "OTHER_CLIENT_ID"
	_, err = r.CreateConnector(ctx, other)
	require.NoError(t, err)
	authorizeURL, err = r.Authorize(ctx, "other", "http://localhost:8084/api"+registry.CallbackPath)
	require.NoError(t, err)
	assert.Empty(t, mustQuery(t, authorizeURL, "prompt"))
}

func Test_AuthorizeRefresh(t *testing.T) {
	// A token which expires at once is refreshed, with its resource, as
	// it's used, and stored
	setInterval(t, &registry.RetryInterval, time.Hour)
	setInterval(t, &registry.ConnectJitter, 10*time.Millisecond)
	ctx := t.Context()
	server := test.NewServer(t, test.WithAuth(), test.WithTokenLifetime(5))
	sdkmcp.AddTool(server.MCP, &sdkmcp.Tool{Name: "echo", Description: "Echo"}, func(context.Context, *sdkmcp.CallToolRequest, struct{}) (*sdkmcp.CallToolResult, any, error) {
		return &sdkmcp.CallToolResult{}, nil, nil
	})
	tk, err := toolkit.New(ctx)
	require.NoError(t, err)
	credentials := newSecrets(nil)
	r, err := registry.New(registry.WithToolkit(tk), registry.WithCredentialsProvider(credentials), registry.WithName("test", "1.0"))
	require.NoError(t, err)
	first := authorized(t, r, server, credentials)

	// It's connected, with a refreshed token, which is stored
	run(t, r)
	require.Eventually(t, func() bool { return status(t, r, "secure").Connected }, 5*time.Second, 5*time.Millisecond)
	assert.Equal(t, schema.AuthAuthorized, status(t, r, "secure").Auth)
	assert.Positive(t, server.Refreshed())
	require.Eventually(t, func() bool {
		credential, err := credentials.credential(t, "secure")
		return err == nil && credential.Token != nil && credential.Token.AccessToken != first.Token.AccessToken
	}, 5*time.Second, 5*time.Millisecond)
}

func Test_AuthorizeRevoked(t *testing.T) {
	// A token whose refresh is refused, as it was revoked, needs to be
	// authorized again
	setInterval(t, &registry.RetryInterval, time.Hour)
	setInterval(t, &registry.ConnectJitter, 10*time.Millisecond)
	ctx := t.Context()
	server := test.NewServer(t, test.WithAuth(), test.WithTokenLifetime(5))
	sdkmcp.AddTool(server.MCP, &sdkmcp.Tool{Name: "echo", Description: "Echo"}, func(context.Context, *sdkmcp.CallToolRequest, struct{}) (*sdkmcp.CallToolResult, any, error) {
		return &sdkmcp.CallToolResult{}, nil, nil
	})
	tk, err := toolkit.New(ctx)
	require.NoError(t, err)
	credentials := newSecrets(nil)
	r, err := registry.New(registry.WithToolkit(tk), registry.WithCredentialsProvider(credentials), registry.WithName("test", "1.0"))
	require.NoError(t, err)
	authorized(t, r, server, credentials)

	// Its token is refreshed as it connects, which is refused, as it was
	// revoked, so it isn't tried again
	server.Revoke()
	run(t, r)
	require.Eventually(t, func() bool { return status(t, r, "secure").Auth == schema.AuthRequired }, 5*time.Second, 5*time.Millisecond)
	assert.False(t, status(t, r, "secure").Connected)
}

// authorized creates the connector "secure", for the server, and
// authorizes it, before the registry runs, and returns its credential, as
// it was stored
func authorized(t *testing.T, r *registry.Registry, server *test.Server, credentials *secrets) *schema.Credential {
	t.Helper()
	ctx := t.Context()
	_, err := r.CreateConnector(ctx, connector("secure", server.URL))
	require.NoError(t, err)
	callback := "http://localhost:8084/api" + registry.CallbackPath
	authorizeURL, err := r.Authorize(ctx, "secure", callback)
	require.NoError(t, err)
	redirect, err := server.Approve(authorizeURL)
	require.NoError(t, err)
	to, err := url.Parse(redirect)
	require.NoError(t, err)
	_, err = r.Callback(ctx, to.Query().Get("state"), to.Query().Get("code"), "")
	require.NoError(t, err)
	credential, err := credentials.credential(t, "secure")
	require.NoError(t, err)
	require.NotNil(t, credential.Token)
	return credential
}

// toolCount returns how many tools the toolkit has, in the namespace
func toolCount(t *testing.T, tk *toolkit.Toolkit, namespace string) int {
	t.Helper()
	return len(toolNames(t, tk, namespace))
}

// mustQuery returns the URL's query parameter
func mustQuery(t *testing.T, raw, key string) string {
	t.Helper()
	u, err := url.Parse(raw)
	require.NoError(t, err)
	return u.Query().Get(key)
}

func Test_AuthorizeClient(t *testing.T) {
	setInterval(t, &registry.RetryInterval, time.Hour)
	setInterval(t, &registry.ConnectJitter, 10*time.Millisecond)
	ctx := t.Context()
	server := test.NewServer(t, test.WithAuth())
	callback := "http://localhost:8084/api" + registry.CallbackPath
	server.Client("fixed", "s3cret", callback)
	provider := newSecrets(nil)
	credentials := provider
	r, err := registry.New(registry.WithCredentialsProvider(provider))
	require.NoError(t, err)
	run(t, r)

	// A connector with its own client, whose credentials are named, isn't
	// valid while they don't exist, nor with a secret without an identifier,
	// or a name which isn't one
	c := connector("fixed", server.URL)
	c.ClientIDCredential, c.ClientSecretCredential = "CLIENT_ID", "CLIENT_SECRET"
	_, err = r.CreateConnector(ctx, c)
	assert.ErrorIs(t, err, llm.ErrBadParameter)
	bad := c
	bad.ClientIDCredential = ""
	_, err = r.CreateConnector(ctx, bad)
	assert.ErrorIs(t, err, llm.ErrBadParameter)
	bad.ClientIDCredential = "${CLIENT_ID}"
	_, err = r.CreateConnector(ctx, bad)
	assert.ErrorIs(t, err, llm.ErrBadParameter)

	// Once they do, it's created, with their names
	provider.put("CLIENT_ID", "fixed")
	provider.put("CLIENT_SECRET", "s3cret")
	created, err := r.CreateConnector(ctx, c)
	require.NoError(t, err)
	assert.Equal(t, "CLIENT_ID", created.ClientIDCredential)
	assert.Equal(t, "CLIENT_SECRET", created.ClientSecretCredential)
	require.Eventually(t, func() bool { return status(t, r, "fixed").Auth == schema.AuthRequired }, 5*time.Second, 5*time.Millisecond)

	// And it's authorized as its client, rather than one which is
	// registered, with its secret, which aren't kept, but are got from the
	// provider each time
	authorizeURL, err := r.Authorize(ctx, "fixed", callback)
	require.NoError(t, err)
	assert.Equal(t, "fixed", mustQuery(t, authorizeURL, "client_id"))
	redirect, err := server.Approve(authorizeURL)
	require.NoError(t, err)
	_, err = r.Callback(ctx, mustQuery(t, redirect, "state"), mustQuery(t, redirect, "code"), "")
	require.NoError(t, err)
	require.Eventually(t, func() bool { return status(t, r, "fixed").Connected }, 5*time.Second, 5*time.Millisecond)
	credential, err := credentials.credential(t, "fixed")
	require.NoError(t, err)
	assert.Equal(t, "CLIENT_ID", credential.ClientCredential)
	assert.Empty(t, credential.ClientID, "its identifier isn't kept")
	assert.Empty(t, credential.ClientSecret, "its secret isn't kept")
	assert.Equal(t, server.URL, credential.URL)
}

func Test_AuthorizeChanges(t *testing.T) {
	setInterval(t, &registry.RetryInterval, time.Hour)
	setInterval(t, &registry.ConnectJitter, 10*time.Millisecond)
	ctx := t.Context()
	server := test.NewServer(t, test.WithAuth())
	sdkmcp.AddTool(server.MCP, &sdkmcp.Tool{Name: "echo", Description: "Echo"}, func(context.Context, *sdkmcp.CallToolRequest, struct{}) (*sdkmcp.CallToolResult, any, error) {
		return &sdkmcp.CallToolResult{}, nil, nil
	})
	tk, err := toolkit.New(ctx)
	require.NoError(t, err)
	credentials := newSecrets(nil)
	r, err := registry.New(registry.WithToolkit(tk), registry.WithCredentialsProvider(credentials))
	require.NoError(t, err)
	run(t, r)
	callback := "http://localhost:8084/api" + registry.CallbackPath
	signIn := func(name string) (string, string) {
		t.Helper()
		authorizeURL, err := r.Authorize(ctx, name, callback)
		require.NoError(t, err)
		redirect, err := server.Approve(authorizeURL)
		require.NoError(t, err)
		return mustQuery(t, redirect, "state"), mustQuery(t, redirect, "code")
	}

	t.Run("Deleted", func(t *testing.T) {
		// A sign-in which finishes once its connector is deleted doesn't
		// keep a credential for it, nor for one created with its name
		_, err := r.CreateConnector(ctx, connector("deleted", server.URL))
		require.NoError(t, err)
		require.Eventually(t, func() bool { return status(t, r, "deleted").Auth == schema.AuthRequired }, 5*time.Second, 5*time.Millisecond)
		state, code := signIn("deleted")
		_, err = r.DeleteConnector(ctx, "deleted")
		require.NoError(t, err)
		_, err = r.CreateConnector(ctx, connector("deleted", server.URL))
		require.NoError(t, err)
		_, err = r.Callback(ctx, state, code, "")
		assert.ErrorIs(t, err, llm.ErrNotFound)
		_, err = credentials.credential(t, "deleted")
		assert.ErrorIs(t, err, goauth.ErrNotFound)
	})

	t.Run("Changed", func(t *testing.T) {
		// Nor once its server is another
		other := test.NewServer(t)
		_, err := r.CreateConnector(ctx, connector("changed", server.URL))
		require.NoError(t, err)
		require.Eventually(t, func() bool { return status(t, r, "changed").Auth == schema.AuthRequired }, 5*time.Second, 5*time.Millisecond)
		state, code := signIn("changed")
		_, err = r.UpdateConnector(ctx, "changed", schema.ConnectorMeta{URL: other.URL})
		require.NoError(t, err)
		_, err = r.Callback(ctx, state, code, "")
		assert.ErrorIs(t, err, llm.ErrConflict)
		_, err = credentials.credential(t, "changed")
		assert.ErrorIs(t, err, goauth.ErrNotFound)
	})

	t.Run("Moved", func(t *testing.T) {
		// A connector which is signed in to, and moved to another server,
		// doesn't send it its token, and its credential is deleted, and the
		// tools of the server it was connected to are cleared
		other := test.NewServer(t, test.WithAuth())
		_, err := r.CreateConnector(ctx, connector("moved", server.URL))
		require.NoError(t, err)
		require.Eventually(t, func() bool { return status(t, r, "moved").Auth == schema.AuthRequired }, 5*time.Second, 5*time.Millisecond)
		state, code := signIn("moved")
		_, err = r.Callback(ctx, state, code, "")
		require.NoError(t, err)
		require.Eventually(t, func() bool { return toolCount(t, tk, "moved") == 1 }, 5*time.Second, 5*time.Millisecond)
		updated, err := r.UpdateConnector(ctx, "moved", schema.ConnectorMeta{URL: other.URL})
		require.NoError(t, err)
		assert.Equal(t, schema.AuthRequired, updated.Auth)
		for _, header := range other.Headers() {
			assert.Empty(t, header.Get("Authorization"), "its token isn't sent to another server")
		}
		_, err = credentials.credential(t, "moved")
		assert.ErrorIs(t, err, goauth.ErrNotFound)
		assert.Zero(t, toolCount(t, tk, "moved"), "the tools of the server it was connected to are cleared")
	})

}

// secrets is a credentials provider, whose credentials are its own, and
// which keeps those which are set
type secrets struct {
	mu     sync.Mutex
	values map[string]string
}

var _ registry.CredentialsProvider = (*secrets)(nil)

// newSecrets returns a credentials provider with the credentials
func newSecrets(values map[string]string) *secrets {
	s := &secrets{values: make(map[string]string)}
	for key, value := range values {
		s.values[key] = value
	}
	return s
}

// put sets a credential
func (s *secrets) put(key, value string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.values[key] = value
}

// credential returns how the connector's server is signed in to, as the
// registry kept it, or ErrNotFound
func (s *secrets) credential(t *testing.T, name string) (*schema.Credential, error) {
	t.Helper()
	value, err := s.Get(t.Context(), registry.CredentialKey(name))
	if err != nil {
		return nil, err
	}
	var credential schema.Credential
	require.NoError(t, json.Unmarshal(value, &credential))
	return &credential, nil
}

// Get returns the credential, as JSON: as it was set, or a string
func (s *secrets) Get(_ context.Context, key string) (json.RawMessage, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	value, ok := s.values[key]
	if !ok {
		return nil, goauth.ErrNotFound.Withf("credential %q isn't set", key)
	} else if json.Valid([]byte(value)) {
		return json.RawMessage(value), nil
	}
	return json.Marshal(value)
}

func (s *secrets) Set(_ context.Context, key string, value json.RawMessage) error {
	s.put(key, string(value))
	return nil
}

func (s *secrets) Delete(_ context.Context, key string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.values[key]; !ok {
		return goauth.ErrNotFound.Withf("credential %q isn't set", key)
	}
	delete(s.values, key)
	return nil
}

// Expand replaces each placeholder with its credential, as it was put
func (s *secrets) Expand(_ context.Context, value string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var err error
	result := os.Expand(value, func(key string) string {
		v, ok := s.values[key]
		if !ok {
			err = errors.Join(err, goauth.ErrNotFound.Withf("credential %q isn't set", key))
		}
		return v
	})
	if err != nil {
		return "", err
	}
	return result, nil
}
