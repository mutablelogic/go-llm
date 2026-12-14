package geo_test

import (
	"testing"

	// Packages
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
