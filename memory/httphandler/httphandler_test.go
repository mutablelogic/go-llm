package httphandler_test

import (
	"context"
	"net/http"
	"testing"

	// Packages
	memory "github.com/mutablelogic/go-llm/memory"
	httphandler "github.com/mutablelogic/go-llm/memory/httphandler"
	schema "github.com/mutablelogic/go-llm/memory/schema"
	test "github.com/mutablelogic/go-llm/registry/test"
	httprouter "github.com/mutablelogic/go-server/pkg/httprouter"
	assert "github.com/stretchr/testify/assert"
	require "github.com/stretchr/testify/require"
)

func Test_Details(t *testing.T) {
	m, err := memory.New(t.Context(), memory.NewStore())
	require.NoError(t, err)
	server := test.NewServerFunc(t, func(router *httprouter.Router) error {
		return httphandler.RegisterHandlers(m, router)
	})

	// None are known
	var details schema.Details
	assert.Equal(t, http.StatusOK, server.JSON(t, http.MethodGet, "memory/detail", nil, &details))
	assert.Equal(t, schema.Details{}, details)

	// Set a value, and decline one, which the memory has
	assert.Equal(t, http.StatusOK, server.JSON(t, http.MethodPut, "memory/detail/location", map[string]any{"value": "Berlin"}, &details))
	assert.True(t, details.Location.Equal(&schema.Detail{Value: "Berlin"}), details.Location)
	assert.Equal(t, http.StatusOK, server.JSON(t, http.MethodPut, "memory/detail/name", map[string]any{"declined": true}, &details))
	assert.True(t, details.Name.Equal(&schema.Detail{Declined: true}), details.Name)
	assert.Equal(t, details, m.Details())

	details = schema.Details{}
	assert.Equal(t, http.StatusOK, server.JSON(t, http.MethodGet, "memory/detail", nil, &details))
	assert.Equal(t, m.Details(), details)

	// Forget one
	details = schema.Details{}
	assert.Equal(t, http.StatusOK, server.JSON(t, http.MethodDelete, "memory/detail/location", nil, &details))
	assert.Nil(t, details.Location)
	assert.True(t, details.Name.Equal(&schema.Detail{Declined: true}), details.Name)

	// Invalid requests
	for _, req := range []struct {
		method, path string
		body         any
	}{
		{http.MethodPut, "memory/detail/age", map[string]any{"value": "42"}},
		{http.MethodPut, "memory/detail/location", map[string]any{"value": "Berlin", "declined": true}},
		{http.MethodPut, "memory/detail/location", map[string]any{}},
		{http.MethodPut, "memory/detail/timezone", map[string]any{"value": "Nowhere"}},
		{http.MethodDelete, "memory/detail/age", nil},
	} {
		assert.Equal(t, http.StatusBadRequest, server.JSON(t, req.method, req.path, req.body, nil), req.path)
	}
}

// lookup names every place Mitte, Berlin, Germany, and finds every time zone
// is Europe/Berlin
type lookup struct{}

func (lookup) PlaceAt(context.Context, float64, float64) (string, error) {
	return "Mitte, Berlin, Germany", nil
}

func (lookup) TimezoneAt(context.Context, float64, float64) (string, error) {
	return "Europe/Berlin", nil
}

func (lookup) PositionOf(context.Context, string) (float64, float64, error) {
	return 52.52, 13.405, nil
}

func Test_Position(t *testing.T) {
	m, err := memory.New(t.Context(), memory.NewStore(), memory.WithLookup(lookup{}))
	require.NoError(t, err)
	server := test.NewServerFunc(t, func(router *httprouter.Router) error {
		return httphandler.RegisterHandlers(m, router)
	})

	// The location is the place, with the position, rounded, and the time
	// zone is the one there
	var details schema.Details
	assert.Equal(t, http.StatusOK, server.JSON(t, http.MethodPut, "memory/position", map[string]any{"lat": 52.5163, "lon": 13.3777, "source": "browser"}, &details))
	require.NotNil(t, details.Location)
	assert.Equal(t, "Mitte, Berlin, Germany", details.Location.Value)
	assert.Equal(t, &schema.Position{Lat: 52.52, Lon: 13.38}, details.Location.Position)
	assert.Equal(t, "browser", details.Location.Source)
	require.NotNil(t, details.Timezone)
	assert.Equal(t, "Europe/Berlin", details.Timezone.Value)
	assert.Equal(t, m.Details(), details)

	// Invalid requests
	for _, body := range []map[string]any{
		{"lat": 91, "lon": 0},
		{"lat": 0, "lon": 181},
		{"lat": 0, "lon": 0, "timezone": "Nowhere"},
		{},
		{"lat": 52.52},
		{"lat": nil, "lon": 13.4},
	} {
		assert.Equal(t, http.StatusBadRequest, server.JSON(t, http.MethodPut, "memory/position", body, nil), body)
	}
}
