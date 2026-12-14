package weatherapi_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	// Packages
	client "github.com/mutablelogic/go-client"
	llm "github.com/mutablelogic/go-llm"
	toolkit "github.com/mutablelogic/go-llm/toolkit"
	weatherapi "github.com/mutablelogic/go-llm/toolkit/weatherapi"
	assert "github.com/stretchr/testify/assert"
	require "github.com/stretchr/testify/require"
)

func TestNamespace(t *testing.T) {
	// The namespace has its name, no system prompt, and its tools, which can
	// be added to a toolkit
	ns, err := weatherapi.New("test-key")
	require.NoError(t, err)
	assert.Equal(t, weatherapi.Name, ns.Name())
	assert.Equal(t, "weatherapi", ns.Name())
	assert.Empty(t, ns.SystemPrompt())
	var names []string
	for _, tool := range ns.Tools() {
		names = append(names, tool.Name())
	}
	assert.ElementsMatch(t, []string{"current", "forecast", "alerts"}, names)

	tk, err := toolkit.New(t.Context())
	require.NoError(t, err)
	require.NoError(t, tk.Add(ns))
	prompts, err := tk.SystemPrompts(t.Context(), "weatherapi:*")
	require.NoError(t, err)
	assert.Empty(t, prompts)

	// Without its credential, there's no namespace
	ns, err = weatherapi.New("")
	assert.Error(t, err)
	assert.Nil(t, ns)
}

func TestTimezoneAt(t *testing.T) {
	// The time zone of the current weather at the coordinates, or none
	var query string
	response := `{"location":{"name":"Berlin","tz_id":"Europe/Berlin"}}`
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		query = r.URL.Query().Get("q")
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(response))
	}))
	defer server.Close()
	ns, err := weatherapi.New("test-key", client.OptEndpoint(server.URL))
	require.NoError(t, err)
	timezoneAt := ns.(interface {
		TimezoneAt(context.Context, float64, float64) (string, error)
	}).TimezoneAt
	zone, err := timezoneAt(t.Context(), 52.52, -13.38)
	require.NoError(t, err)
	assert.Equal(t, "Europe/Berlin", zone)
	assert.Equal(t, "52.52,-13.38", query)

	response = `{"location":{"name":"Nowhere"}}`
	_, err = timezoneAt(t.Context(), 0, 0)
	assert.ErrorIs(t, err, llm.ErrNotFound)
}
