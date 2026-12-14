/*
geo is the namespace of tools which find places: by their names, or
addresses, those of a kind near coordinates, such as cafes near the person,
and the place at coordinates. The places are OpenStreetMap's, from a
Nominatim server, whose usage policy, when it's the public one, has to be
followed: https://operations.osmfoundation.org/policies/nominatim/
*/
package geo

import (
	"context"
	"slices"
	"strings"

	// Packages
	client "github.com/mutablelogic/go-client"
	llm "github.com/mutablelogic/go-llm"
	toolkit "github.com/mutablelogic/go-llm/toolkit"
	httpclient "github.com/mutablelogic/go-llm/toolkit/openstreetmap/httpclient"
	toolschema "github.com/mutablelogic/go-llm/toolkit/schema"
	eventschema "github.com/mutablelogic/go-server/broadcaster/schema"
)

////////////////////////////////////////////////////////////////////////////////
// TYPES

// namespace is the namespace of the geo tools
type namespace struct {
	client *httpclient.Client
	tools  []llm.Tool
}

var _ toolkit.Namespace = (*namespace)(nil)

////////////////////////////////////////////////////////////////////////////////
// GLOBALS

// Name is the name of the namespace of the geo tools
const Name = "geo"

// systemPrompt says how the tools are used, that places near coordinates are a
// sample, how their data is attributed, and when they aren't used, as the
// server they use is shared
const systemPrompt = `Find places with geo:search: by name or address, with query alone, or of a kind near coordinates, with a kind as query, such as pharmacy, and near. Results near coordinates are ordered by distance. radius is in kilometres, 2 when it isn't given. Ask for details when the answer needs opening hours, a website, or access, such as for wheelchairs. Name what's at coordinates with geo:reverse. Link each place you name to its coordinates, as a geo URI, such as [Livraria Lello](geo:41.1469,-8.6115), which shows it on a map. Say the places are from OpenStreetMap, once in an answer, not for each place. Don't search for places the person didn't ask about, such as in scheduled tasks, or search one area after another to cover a larger one.`

////////////////////////////////////////////////////////////////////////////////
// LIFECYCLE

// New returns the namespace of the geo tools, which share a client for the
// Nominatim server at the endpoint, such as httpclient.PublicEndpoint, whose
// usage policy has to be followed, or one's own
func New(endpoint string, opts ...client.ClientOpt) (toolkit.Namespace, error) {
	client, err := httpclient.New(endpoint, opts...)
	if err != nil {
		return nil, err
	}
	return &namespace{
		client: client,
		tools: []llm.Tool{
			&search{client: client},
			&reverse{client: client},
		},
	}, nil
}

////////////////////////////////////////////////////////////////////////////////
// PUBLIC METHODS

func (namespace) Name() string {
	return Name
}

// Description returns what the namespace's tools are for
func (namespace) Description() string {
	return "Places from OpenStreetMap: by name or address, of a kind nearby, and at coordinates"
}

// SystemPrompt returns how the tools are used, and when they aren't
func (namespace) SystemPrompt() string {
	return systemPrompt
}

// Type returns that the namespace's tools are built in
func (namespace) Type() string { return toolschema.NamespaceBuiltin }

// Watch sends the namespace's tools, which don't change
func (ns *namespace) Watch(ctx context.Context, ch chan<- eventschema.Change) error {
	return toolkit.WatchTools(ctx, ch, ns.Tools())
}

func (n namespace) Tools() []llm.Tool {
	return slices.Clone(n.tools)
}

// PlaceAt returns the name of the place at the coordinates, such as "Mitte,
// Berlin, Germany": its part of the city, the city, and the country, which it
// has, or its address, when it has none of them
func (n namespace) PlaceAt(ctx context.Context, lat, lon float64) (string, error) {
	place, err := n.client.Reverse(ctx, &httpclient.ReverseRequest{Lat: lat, Lon: lon, Zoom: httpclient.ZoomNeighbourhood})
	if err != nil {
		return "", err
	}
	var parts []string
	for _, part := range []string{place.Address.District(), place.Address.City(), place.Address.Country()} {
		if part = strings.TrimSpace(part); part != "" && !slices.Contains(parts, part) {
			parts = append(parts, part)
		}
	}
	if len(parts) == 0 {
		return strings.TrimSpace(place.DisplayName), nil
	}
	return strings.Join(parts, ", "), nil
}

// PositionOf returns the coordinates of the place, such as Lisbon, the best
// known, when there's more than one, or ErrNotFound, when there's none
func (n namespace) PositionOf(ctx context.Context, place string) (float64, float64, error) {
	places, err := n.client.Search(ctx, &httpclient.SearchRequest{Query: place, Limit: 1})
	if err != nil {
		return 0, 0, err
	} else if len(places) == 0 {
		return 0, 0, llm.ErrNotFound.Withf("no place is called %q", place)
	}
	return float64(places[0].Lat), float64(places[0].Lon), nil
}
