//go:build !client

package main

import (
	"context"
	"strings"
	"sync"
	"sync/atomic"

	// Packages
	llm "github.com/mutablelogic/go-llm"
	memory "github.com/mutablelogic/go-llm/memory"
	toolkit "github.com/mutablelogic/go-llm/toolkit"
	geo "github.com/mutablelogic/go-llm/toolkit/geo"
	weatherapi "github.com/mutablelogic/go-llm/toolkit/weatherapi"
	tzf "github.com/ringsaturn/tzf"
)

///////////////////////////////////////////////////////////////////////////////
// TYPES

// positionLookup names the place at a position, and finds its time zone, with
// the namespaces of the toolkit which can, once it's set, as the memory is
// made before it
type positionLookup struct {
	tools atomic.Pointer[toolkit.Toolkit]
}

var _ memory.Lookup = (*positionLookup)(nil)

///////////////////////////////////////////////////////////////////////////////
// GLOBALS

// The namespaces which name places, and find them, and which find time
// zones, the first
// which the toolkit has, and can, being used
var (
	placeNamespaces    = []string{geo.Name}
	timezoneNamespaces = []string{weatherapi.Name}
)

// timezones finds the time zone at coordinates, without sending them
// anywhere, from boundaries which are built in: those of OpenStreetMap, ©
// its contributors, under the ODbL, by timezone-boundary-builder. It's made
// when it's first used, as that takes a moment, and a lot of memory.
var timezones = sync.OnceValues(tzf.NewDefaultFinder)

///////////////////////////////////////////////////////////////////////////////
// PUBLIC METHODS

// PlaceAt returns the name of the place at the coordinates, from the first
// namespace which can name it
func (l *positionLookup) PlaceAt(ctx context.Context, lat, lon float64) (string, error) {
	return lookupWith(l, placeNamespaces, func(ns interface {
		PlaceAt(context.Context, float64, float64) (string, error)
	}) (string, error) {
		return ns.PlaceAt(ctx, lat, lon)
	})
}

// PositionOf returns the coordinates of the place, from the first namespace
// which can find them
func (l *positionLookup) PositionOf(ctx context.Context, place string) (float64, float64, error) {
	position, err := lookupWith(l, placeNamespaces, func(ns interface {
		PositionOf(context.Context, string) (float64, float64, error)
	}) ([2]float64, error) {
		lat, lon, err := ns.PositionOf(ctx, place)
		return [2]float64{lat, lon}, err
	})
	return position[0], position[1], err
}

// TimezoneAt returns the time zone at the coordinates, from the boundaries
// which are built in, or the first namespace which can find it, when they
// have none, such as in the sea
func (l *positionLookup) TimezoneAt(ctx context.Context, lat, lon float64) (string, error) {
	if finder, err := timezones(); err == nil {
		if zone := strings.TrimSpace(finder.GetTimezoneName(lon, lat)); zone != "" && !strings.HasPrefix(zone, "Etc/") {
			return zone, nil
		}
	}
	return lookupWith(l, timezoneNamespaces, func(ns interface {
		TimezoneAt(context.Context, float64, float64) (string, error)
	}) (string, error) {
		return ns.TimezoneAt(ctx, lat, lon)
	})
}

///////////////////////////////////////////////////////////////////////////////
// PRIVATE FUNCTIONS

// lookupWith returns the first answer of the namespaces, which the toolkit
// has, and which are a T, or the last error, or ErrNotImplemented, when
// there's none which can answer
func lookupWith[T, R any](l *positionLookup, names []string, fn func(T) (R, error)) (R, error) {
	var none R
	tools := l.tools.Load()
	if tools == nil {
		return none, llm.ErrNotImplemented.With("the toolkit isn't ready")
	}
	var err error = llm.ErrNotImplemented.With("nothing can look it up")
	for _, name := range names {
		ns, ok := tools.Namespace(name)
		if !ok {
			continue
		}
		lookup, ok := ns.(T)
		if !ok {
			continue
		}
		value, lookupErr := fn(lookup)
		if lookupErr == nil {
			return value, nil
		}
		err = lookupErr
	}
	return none, err
}
