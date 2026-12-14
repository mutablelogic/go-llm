//go:build !client

package main

import (
	"context"
	"errors"
	"slices"
	"testing"

	// Packages
	llm "github.com/mutablelogic/go-llm"
	toolkit "github.com/mutablelogic/go-llm/toolkit"
	geo "github.com/mutablelogic/go-llm/toolkit/geo"
	toolschema "github.com/mutablelogic/go-llm/toolkit/schema"
	weatherapi "github.com/mutablelogic/go-llm/toolkit/weatherapi"
	eventschema "github.com/mutablelogic/go-server/broadcaster/schema"
	assert "github.com/stretchr/testify/assert"
	require "github.com/stretchr/testify/require"
)

// placeNamespace is a namespace, by its name, which names places, or fails
type placeNamespace struct {
	name, place string
	err         error
}

func (n placeNamespace) Name() string       { return n.name }
func (placeNamespace) Description() string  { return "" }
func (placeNamespace) SystemPrompt() string { return "" }
func (placeNamespace) Type() string         { return toolschema.NamespaceBuiltin }
func (placeNamespace) Tools() []llm.Tool    { return nil }
func (n placeNamespace) Watch(ctx context.Context, ch chan<- eventschema.Change) error {
	return toolkit.WatchTools(ctx, ch, nil)
}
func (n placeNamespace) PlaceAt(context.Context, float64, float64) (string, error) {
	return n.place, n.err
}
func (n placeNamespace) PositionOf(context.Context, string) (float64, float64, error) {
	return 38.72, -9.14, n.err
}

func Test_PositionLookup(t *testing.T) {
	ctx := t.Context()
	l := new(positionLookup)

	// Before the toolkit's ready, and without a namespace which can answer
	_, err := l.PlaceAt(ctx, 0, 0)
	assert.ErrorIs(t, err, llm.ErrNotImplemented)
	tools, err := toolkit.New(ctx)
	require.NoError(t, err)
	l.tools.Store(tools)
	_, err = l.PlaceAt(ctx, 0, 0)
	assert.ErrorIs(t, err, llm.ErrNotImplemented)
	_, err = l.TimezoneAt(ctx, 0, 0)
	assert.ErrorIs(t, err, llm.ErrNotImplemented)

	// A namespace, by its name, which can
	ns := &placeNamespace{name: geo.Name, place: "Mitte, Berlin, Germany"}
	require.NoError(t, tools.Add(ns))
	place, err := l.PlaceAt(ctx, 0, 0)
	require.NoError(t, err)
	assert.Equal(t, "Mitte, Berlin, Germany", place)
	lat, lon, err := l.PositionOf(ctx, "Lisbon")
	require.NoError(t, err)
	assert.Equal(t, [2]float64{38.72, -9.14}, [2]float64{lat, lon})

	// Its error, when it fails
	failing, err := toolkit.New(ctx)
	require.NoError(t, err)
	require.NoError(t, failing.Add(&placeNamespace{name: geo.Name, err: errors.New("down")}))
	l.tools.Store(failing)
	_, err = l.PlaceAt(ctx, 0, 0)
	assert.EqualError(t, err, "down")

	// The namespaces which are asked
	assert.True(t, slices.Contains(placeNamespaces, geo.Name))
	assert.True(t, slices.Contains(timezoneNamespaces, weatherapi.Name))
}
