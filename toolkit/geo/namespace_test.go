package geo_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	// Packages
	client "github.com/mutablelogic/go-client"
	llm "github.com/mutablelogic/go-llm"
	toolkit "github.com/mutablelogic/go-llm/toolkit"
	geo "github.com/mutablelogic/go-llm/toolkit/geo"
	assert "github.com/stretchr/testify/assert"
	require "github.com/stretchr/testify/require"
)

func TestNamespace(t *testing.T) {
	// The namespace has its name, a system prompt, and its tools, which can
	// be added to a toolkit
	ns, err := geo.New("http://localhost:8088")
	require.NoError(t, err)
	assert.Equal(t, "geo", ns.Name())
	assert.Contains(t, ns.SystemPrompt(), "OpenStreetMap")
	var names []string
	for _, tool := range ns.Tools() {
		names = append(names, tool.Name())
		assert.NotNil(t, tool.InputSchema(), tool.Name())
	}
	assert.ElementsMatch(t, []string{"search", "reverse"}, names)

	tk, err := toolkit.New(t.Context())
	require.NoError(t, err)
	require.NoError(t, tk.Add(ns))
	prompts, err := tk.SystemPrompts(t.Context(), "geo:*")
	require.NoError(t, err)
	assert.NotEmpty(t, prompts)

	// Without its endpoint, there's no namespace
	ns, err = geo.New(" ")
	assert.Error(t, err)
	assert.Nil(t, ns)
}

func TestPlaceAt(t *testing.T) {
	// The part of the city, the city, and the country, without repeats, or
	// the address, when there are none
	for response, want := range map[string]string{
		`{"display_name":"1, Street, Berlin","address":{"suburb":"Mitte","city":"Berlin","country":"Germany"}}`: "Mitte, Berlin, Germany",
		`{"display_name":"Monaco","address":{"city":"Monaco","country":"Monaco"}}`:                              "Monaco",
		`{"display_name":"Atlantic Ocean","address":{}}`:                                                        "Atlantic Ocean",
	} {
		var zoom string
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			zoom = r.URL.Query().Get("zoom")
			w.Header().Set("Content-Type", "application/json")
			w.Write([]byte(response))
		}))
		ns, err := geo.New(server.URL, client.OptRateLimit(0))
		require.NoError(t, err)
		place, err := ns.(interface {
			PlaceAt(context.Context, float64, float64) (string, error)
		}).PlaceAt(t.Context(), 52.52, 13.38)
		server.Close()
		require.NoError(t, err)
		assert.Equal(t, want, place)
		assert.Equal(t, "14", zoom)
	}
}

func TestPositionOf(t *testing.T) {
	// The best known place's coordinates, or none
	var query url.Values
	response := `[{"lat":"38.7077507","lon":"-9.1365919","name":"Lisbon"}]`
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		query = r.URL.Query()
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(response))
	}))
	defer server.Close()
	ns, err := geo.New(server.URL, client.OptRateLimit(0))
	require.NoError(t, err)
	positionOf := ns.(interface {
		PositionOf(context.Context, string) (float64, float64, error)
	}).PositionOf
	lat, lon, err := positionOf(t.Context(), "Lisbon")
	require.NoError(t, err)
	assert.Equal(t, 38.7077507, lat)
	assert.Equal(t, -9.1365919, lon)
	assert.Equal(t, "Lisbon", query.Get("q"))
	assert.Equal(t, "1", query.Get("limit"))

	response = `[]`
	_, _, err = positionOf(t.Context(), "Nowhere")
	assert.ErrorIs(t, err, llm.ErrNotFound)
}
