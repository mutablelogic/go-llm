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
	tools []llm.Tool
}

var _ toolkit.Namespace = (*namespace)(nil)

////////////////////////////////////////////////////////////////////////////////
// GLOBALS

// Name is the name of the namespace of the geo tools
const Name = "geo"

// systemPrompt says when the tools are used, as the server they use is shared,
// and how its data is attributed
const systemPrompt = `The geo tools find places, from OpenStreetMap. Use them only when the person asks about a place, or what's near them, and not for searches the person didn't ask for, such as in scheduled tasks, or one after another to cover an area. When you show places, say they're from OpenStreetMap.`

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

// SystemPrompt returns when the tools are used, and how their places are
// attributed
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
