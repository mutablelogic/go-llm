package geo_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"

	// Packages
	client "github.com/mutablelogic/go-client"
	llm "github.com/mutablelogic/go-llm"
	geo "github.com/mutablelogic/go-llm/toolkit/geo"
	httpclient "github.com/mutablelogic/go-llm/toolkit/openstreetmap/httpclient"
	assert "github.com/stretchr/testify/assert"
	require "github.com/stretchr/testify/require"
)

// A cafe 300 m north of the point, one 1.1 km east, one 2.6 km south, which
// is in the area, but further than 2 km, and a museum 5 km away
const (
	pointLat = 52.52
	pointLon = 13.405
	places   = `[
	{"osm_type":"node","osm_id":3,"lat":"52.4966","lon":"13.405","category":"amenity","type":"cafe","name":"South","display_name":"South, Berlin"},
	{"osm_type":"node","osm_id":2,"lat":"52.52","lon":"13.4212","category":"amenity","type":"cafe","name":"East","display_name":"East, Berlin","extratags":{"opening_hours":"Mo-Fr 08:00-18:00"}},
	{"osm_type":"node","osm_id":1,"lat":"52.5227","lon":"13.405","category":"amenity","type":"cafe","name":"North","display_name":"North, Berlin"}
]`
	place = `{"osm_type":"way","osm_id":4,"lat":"52.52","lon":"13.405","category":"building","type":"yes","name":"","display_name":"1, Street, Berlin, Germany","address":{"road":"Street","city":"Berlin","country":"Germany","country_code":"de"}}`
)

// newTools returns the tools, with a client for a fake Nominatim server, and
// the queries the server received
func newTools(t *testing.T) (map[string]llm.Tool, *[]url.Values) {
	t.Helper()
	var queries []url.Values
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		queries = append(queries, r.URL.Query())
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/search":
			w.Write([]byte(places))
		case "/reverse":
			w.Write([]byte(place))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(server.Close)

	ns, err := geo.New(server.URL, client.OptRateLimit(0))
	require.NoError(t, err)
	tools := make(map[string]llm.Tool)
	for _, tool := range ns.Tools() {
		tools[tool.Name()] = tool
	}
	return tools, &queries
}

// run runs the tool with the input, and returns its result
func run(t *testing.T, tool llm.Tool, input string) (geo.Result, error) {
	t.Helper()
	result, err := tool.Run(context.Background(), json.RawMessage(input))
	if err != nil {
		return geo.Result{}, err
	}
	return result.(geo.Result), nil
}

func names(result geo.Result) []string {
	var names []string
	for _, place := range result.Places {
		names = append(names, place.Name)
	}
	return names
}

func TestSearch(t *testing.T) {
	t.Run("Anywhere", func(t *testing.T) {
		// The places of the query, as they're found, with no distances, and
		// the attribution
		tools, queries := newTools(t)
		result, err := run(t, tools["search"], `{"query":"cafe","countrycodes":["de"],"details":true}`)
		require.NoError(t, err)
		assert.Equal(t, []string{"South", "East", "North"}, names(result))
		assert.Equal(t, httpclient.Attribution, result.Attribution)
		assert.Nil(t, result.Places[0].Distance)
		assert.Equal(t, "amenity/cafe", result.Places[0].Kind)
		assert.Equal(t, "N3", result.Places[0].Ref)
		assert.Equal(t, "Mo-Fr 08:00-18:00", result.Places[1].Details["opening_hours"])
		assert.Nil(t, result.Places[0].Parts)

		require.Len(t, *queries, 1)
		query := (*queries)[0]
		assert.Equal(t, "cafe", query.Get("q"))
		assert.Equal(t, "de", query.Get("countrycodes"))
		assert.Equal(t, "5", query.Get("limit"))
		assert.Equal(t, "1", query.Get("extratags"))
		assert.Empty(t, query.Get("viewbox"))
	})

	t.Run("Near", func(t *testing.T) {
		// Those within the radius, the nearest first, with their distances
		tools, queries := newTools(t)
		result, err := run(t, tools["search"], `{"query":"cafe","near":{"lat":52.52,"lon":13.405},"limit":2}`)
		require.NoError(t, err)
		assert.Equal(t, []string{"North", "East"}, names(result))
		require.NotNil(t, result.Places[0].Distance)
		assert.InDelta(t, 0.3, *result.Places[0].Distance, 0.01)
		assert.InDelta(t, 1.1, *result.Places[1].Distance, 0.01)

		// The area is bounded, and more are asked for than are returned
		require.Len(t, *queries, 1)
		query := (*queries)[0]
		assert.Equal(t, "1", query.Get("bounded"))
		assert.Equal(t, "40", query.Get("limit"))
		box := viewbox(t, query.Get("viewbox"))
		assert.Less(t, box[0], pointLon)
		assert.Greater(t, box[2], pointLon)
		assert.Less(t, box[1], pointLat)
		assert.Greater(t, box[3], pointLat)

		// A larger radius has the third
		result, err = run(t, tools["search"], `{"query":"cafe","near":{"lat":52.52,"lon":13.405},"radius":3}`)
		require.NoError(t, err)
		assert.Equal(t, []string{"North", "East", "South"}, names(result))
	})

	t.Run("Area", func(t *testing.T) {
		// The area is the radius around near, as it is, and every limit asks
		// for the same places, so a smaller one has the nearest of a larger
		// one's, and they're asked for once
		tools, queries := newTools(t)
		small, err := run(t, tools["search"], `{"query":"cafe","near":{"lat":52.523456,"lon":13.401234},"radius":1,"limit":1}`)
		require.NoError(t, err)
		box := viewbox(t, (*queries)[0].Get("viewbox"))
		assert.InDelta(t, 13.401234, (box[0]+box[2])/2, 1e-9)
		assert.InDelta(t, 52.523456, (box[1]+box[3])/2, 1e-9)
		assert.InDelta(t, 2/111.19, box[3]-box[1], 1e-4, "a kilometre each way")
		large, err := run(t, tools["search"], `{"query":"cafe","near":{"lat":52.523456,"lon":13.401234},"radius":1,"limit":10}`)
		require.NoError(t, err)
		require.NotEmpty(t, small.Places)
		assert.Equal(t, small.Places[0], large.Places[0])
		assert.Len(t, *queries, 1)
	})
	t.Run("Invalid", func(t *testing.T) {
		tools, queries := newTools(t)
		for _, input := range []string{
			`{}`,
			`{"query":" "}`,
			`{"query":"cafe","limit":11}`,
			`{"query":"cafe","radius":1}`,
			`{"query":"cafe","near":{"lat":0,"lon":0},"radius":51}`,
			`{"query":"cafe","near":{"lat":0,"lon":0},"radius":-1}`,
			`{"query":"cafe","near":{"lat":91,"lon":0}}`,
			`{"query":"cafe","near":{"lat":0,"lon":181}}`,
			`not json`,
		} {
			_, err := run(t, tools["search"], input)
			assert.ErrorIs(t, err, llm.ErrBadParameter, input)
		}
		assert.Empty(t, *queries)
	})
}

func TestReverse(t *testing.T) {
	// The place, with the parts of its address
	tools, queries := newTools(t)
	result, err := run(t, tools["reverse"], `{"lat":52.52,"lon":13.405,"zoom":18}`)
	require.NoError(t, err)
	require.Len(t, result.Places, 1)
	assert.Equal(t, "1, Street, Berlin, Germany", result.Places[0].Address)
	assert.Equal(t, "Berlin", result.Places[0].Parts["city"])
	assert.Equal(t, "W4", result.Places[0].Ref)
	assert.Equal(t, httpclient.Attribution, result.Attribution)
	require.Len(t, *queries, 1)
	assert.Equal(t, "18", (*queries)[0].Get("zoom"))

	// Coordinates which aren't on Earth
	_, err = run(t, tools["reverse"], `{"lat":91,"lon":0}`)
	assert.ErrorIs(t, err, llm.ErrBadParameter)
}

// viewbox returns the area's lowest longitude, lowest latitude, highest
// longitude and highest latitude
func viewbox(t *testing.T, value string) []float64 {
	t.Helper()
	parts := strings.Split(value, ",")
	require.Len(t, parts, 4)
	box := make([]float64, 4)
	for i, part := range parts {
		v, err := strconv.ParseFloat(part, 64)
		require.NoError(t, err)
		box[i] = v
	}
	return box
}
