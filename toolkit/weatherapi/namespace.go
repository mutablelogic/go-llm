package weatherapi

import (
	"context"
	"slices"
	"strconv"

	// Packages
	client "github.com/mutablelogic/go-client"
	llm "github.com/mutablelogic/go-llm"
	toolkit "github.com/mutablelogic/go-llm/toolkit"
	toolschema "github.com/mutablelogic/go-llm/toolkit/schema"
	httpclient "github.com/mutablelogic/go-llm/toolkit/weatherapi/httpclient"
	eventschema "github.com/mutablelogic/go-server/broadcaster/schema"
)

////////////////////////////////////////////////////////////////////////////////
// TYPES

// namespace is the namespace of the WeatherAPI tools
type namespace struct {
	client *httpclient.Client
	tools  []llm.Tool
}

var _ toolkit.Namespace = (*namespace)(nil)

////////////////////////////////////////////////////////////////////////////////
// GLOBALS

// Name is the name of the namespace of the WeatherAPI tools
const Name = "weatherapi"

////////////////////////////////////////////////////////////////////////////////
// LIFECYCLE

// New returns the namespace of the WeatherAPI tools, which share a client with the API key
func New(apiKey string, opts ...client.ClientOpt) (toolkit.Namespace, error) {
	client, err := httpclient.New(apiKey, opts...)
	if err != nil {
		return nil, err
	}
	return &namespace{
		client: client,
		tools: []llm.Tool{
			&currentWeather{client: client},
			&forecastWeather{client: client},
			&alertsWeather{client: client},
		},
	}, nil
}

////////////////////////////////////////////////////////////////////////////////
// PUBLIC METHODS

func (namespace) Name() string {
	return Name
}

// SystemPrompt returns no system prompt, as the tools' descriptions say how
// to use them
// Description returns what the namespace's tools are for
func (namespace) Description() string {
	return "Current weather, forecasts and alerts, from WeatherAPI"
}

func (namespace) SystemPrompt() string {
	return ""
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

// TimezoneAt returns the time zone at the coordinates, by its IANA name, such
// as Europe/Berlin, from the current weather there, or ErrNotFound, when
// WeatherAPI doesn't say it
func (n namespace) TimezoneAt(ctx context.Context, lat, lon float64) (string, error) {
	query := strconv.FormatFloat(lat, 'f', -1, 64) + "," + strconv.FormatFloat(lon, 'f', -1, 64)
	weather, err := n.client.Current(ctx, &httpclient.CurrentWeatherRequest{Query: query})
	if err != nil {
		return "", err
	} else if weather.Location == nil || weather.Location.Timezone == "" {
		return "", llm.ErrNotFound.With("no time zone at the coordinates")
	}
	return weather.Location.Timezone, nil
}
