//go:build !client

package main

import (
	"context"
	"errors"
	"runtime"
	"slices"
	"testing"
	"time"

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

func Test_Timezones(t *testing.T) {
	// The time zones at places, from the boundaries which are built in,
	// without a namespace, and none in the sea, so a namespace is asked
	var before, after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)
	start := time.Now()
	finder, err := timezones()
	require.NoError(t, err)
	made := time.Since(start)
	runtime.GC()
	runtime.ReadMemStats(&after)
	t.Logf("made in %v, with %d MiB", made, (int64(after.HeapAlloc)-int64(before.HeapAlloc))>>20)

	l := new(positionLookup)
	tools, err := toolkit.New(t.Context())
	require.NoError(t, err)
	l.tools.Store(tools)
	start = time.Now()
	for _, place := range []struct {
		lat, lon float64
		zone     string
	}{
		{52.52, 13.40, "Europe/Berlin"},
		{38.72, -9.14, "Europe/Lisbon"},
		{40.71, -74.01, "America/New_York"},
		{-33.87, 151.21, "Australia/Sydney"},
		{35.68, 139.69, "Asia/Tokyo"},
		{51.51, -0.13, "Europe/London"},
	} {
		zone, err := l.TimezoneAt(t.Context(), place.lat, place.lon)
		require.NoError(t, err)
		assert.Equal(t, place.zone, zone)
	}
	t.Logf("6 found in %v", time.Since(start))
	t.Logf("the Atlantic is %q", finder.GetTimezoneName(-30, 30))
	_, err = l.TimezoneAt(t.Context(), 30, -30)
	assert.ErrorIs(t, err, llm.ErrNotImplemented)
}
