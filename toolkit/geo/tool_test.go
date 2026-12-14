package geo_test

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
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

func TestArea(t *testing.T) {
	// The area has every place within the radius, in every direction,
	// however far from the equator, and every longitude, when it reaches a
	// pole
	tools, queries := newTools(t)
	box := func(lat, lon, radius float64) []float64 {
		t.Helper()
		*queries = nil
		_, err := run(t, tools["search"], fmt.Sprintf(`{"query":"cafe","near":{"lat":%v,"lon":%v},"radius":%v}`, lat, lon, radius))
		require.NoError(t, err)
		require.Len(t, *queries, 1)
		return viewbox(t, (*queries)[0].Get("viewbox"))
	}
	inside := func(box []float64, lat, lon float64) bool {
		return lon >= box[0] && lat >= box[1] && lon <= box[2] && lat <= box[3]
	}

	// A place 49.99 km from 80° north, nearer the pole, but further east
	assert.True(t, inside(box(80, 0, 50), 80.010008091, 2.589830701))

	// Places just within the radius, in every direction
	for _, lat := range []float64{0, 45, -60, 80, 89} {
		b := box(lat, 10, 50)
		for bearing := 0.0; bearing < 360; bearing += 5 {
			plat, plon := destination(lat, 10, bearing, 49.99)
			assert.True(t, inside(b, plat, plon), "%v° at %v°", bearing, lat)
		}
	}

	// A circle which reaches a pole has every longitude
	b := box(89.9, 10, 50)
	assert.Equal(t, []float64{-180, b[1], 180, 90}, b)
}

// destination returns the point the distance, in kilometres, from the point,
// on the bearing, in degrees
func destination(lat, lon, bearing, distance float64) (float64, float64) {
	const radians = math.Pi / 180
	angle := distance / 6371.0
	lat1, lon1, theta := lat*radians, lon*radians, bearing*radians
	lat2 := math.Asin(math.Sin(lat1)*math.Cos(angle) + math.Cos(lat1)*math.Sin(angle)*math.Cos(theta))
	lon2 := lon1 + math.Atan2(math.Sin(theta)*math.Sin(angle)*math.Cos(lat1), math.Cos(angle)-math.Sin(lat1)*math.Sin(lat2))
	return lat2 / radians, lon2 / radians
}

// newGrid returns the search tool, with a fake Nominatim server which has a
// place every spacing degrees around the point, and returns those in a
// viewbox, the furthest from its centre first, up to the limit, as Nominatim
// ranks them by how well known they are, not how near. It also returns the
// queries the server received
func newGrid(t *testing.T, spacing float64) (llm.Tool, *[]url.Values) {
	t.Helper()
	type cell struct{ lat, lon float64 }
	var grid []cell
	for i := -100; i <= 100; i++ {
		for j := -100; j <= 100; j++ {
			grid = append(grid, cell{pointLat + float64(i)*spacing, pointLon + float64(j)*spacing*1.6})
		}
	}
	var queries []url.Values
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		query := r.URL.Query()
		queries = append(queries, query)
		box := viewbox(t, query.Get("viewbox"))
		limit, err := strconv.Atoi(query.Get("limit"))
		require.NoError(t, err)
		var inside []int
		for i, c := range grid {
			if c.lon >= box[0] && c.lon <= box[2] && c.lat >= box[1] && c.lat <= box[3] {
				inside = append(inside, i)
			}
		}
		centre := func(i int) float64 {
			return math.Hypot(grid[i].lat-(box[1]+box[3])/2, grid[i].lon-(box[0]+box[2])/2)
		}
		slices.SortStableFunc(inside, func(a, b int) int { return cmp.Compare(centre(b), centre(a)) })
		if len(inside) > limit {
			inside = inside[:limit]
		}
		var places []string
		for _, i := range inside {
			places = append(places, fmt.Sprintf(`{"osm_type":"node","osm_id":%d,"lat":"%v","lon":"%v","category":"amenity","type":"cafe","name":"%d","display_name":"%d, Berlin"}`, i, grid[i].lat, grid[i].lon, i, i))
		}
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte("[" + strings.Join(places, ",") + "]"))
	}))
	t.Cleanup(server.Close)

	ns, err := geo.New(server.URL, client.OptRateLimit(0))
	require.NoError(t, err)
	for _, tool := range ns.Tools() {
		if tool.Name() == "search" {
			return tool, &queries
		}
	}
	t.Fatal("no search tool")
	return nil, nil
}

func TestNarrow(t *testing.T) {
	distances := func(result geo.Result) []float64 {
		var distances []float64
		for _, place := range result.Places {
			require.NotNil(t, place.Distance)
			distances = append(distances, *place.Distance)
		}
		return distances
	}

	t.Run("Sparse", func(t *testing.T) {
		// Fewer than Nominatim's most within the radius, so one search has
		// them all, and the nearest are found
		tool, queries := newGrid(t, 0.005)
		result, err := run(t, tool, `{"query":"cafe","near":{"lat":52.52,"lon":13.405},"radius":1.5,"limit":3}`)
		require.NoError(t, err)
		assert.Len(t, *queries, 1)
		assert.Equal(t, []float64{0, 0.54, 0.54}, distances(result))
	})

	t.Run("Edge", func(t *testing.T) {
		// A place just beyond the radius, which is 1.5518 km away, isn't in
		// it, though its distance, rounded, is
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.Write([]byte(`[{"osm_type":"node","osm_id":1,"lat":"52.53","lon":"13.421","category":"amenity","type":"cafe","name":"Edge"}]`))
		}))
		t.Cleanup(server.Close)
		ns, err := geo.New(server.URL, client.OptRateLimit(0))
		require.NoError(t, err)
		for _, tool := range ns.Tools() {
			if tool.Name() == "search" {
				result, err := run(t, tool, `{"query":"cafe","near":{"lat":52.52,"lon":13.405},"radius":1.5509}`)
				require.NoError(t, err)
				assert.Empty(t, result.Places)
				result, err = run(t, tool, `{"query":"cafe","near":{"lat":52.52,"lon":13.405},"radius":1.5519}`)
				require.NoError(t, err)
				assert.Equal(t, []float64{1.55}, distances(result))
			}
		}
	})

	t.Run("Dense", func(t *testing.T) {
		// Hundreds within the radius, so the area is narrowed until one has
		// them all, and the nearest are found
		tool, queries := newGrid(t, 0.0005)
		result, err := run(t, tool, `{"query":"cafe","near":{"lat":52.52,"lon":13.405},"radius":1.5,"limit":5}`)
		require.NoError(t, err)
		assert.Len(t, *queries, 3)
		assert.Equal(t, []float64{0, 0.05, 0.05, 0.06, 0.06}, distances(result))
	})

	t.Run("Beyond", func(t *testing.T) {
		// The smallest area has fewer than the limit, so the rest are some
		// of those beyond it, each once
		tool, _ := newGrid(t, 0.0005)
		result, err := run(t, tool, `{"query":"cafe","near":{"lat":52.52,"lon":13.405},"radius":1.5,"limit":10}`)
		require.NoError(t, err)
		require.Len(t, result.Places, 10)
		assert.Equal(t, []float64{0, 0.05, 0.05, 0.06, 0.06}, distances(result)[:5])
		refs := make(map[string]bool)
		for _, place := range result.Places {
			assert.False(t, refs[place.Ref], "once each")
			refs[place.Ref] = true
		}
	})

	t.Run("Crowded", func(t *testing.T) {
		// Even the smallest area has more than Nominatim returns, so three
		// searches, and the nearest of what's found
		tool, queries := newGrid(t, 0.00002)
		result, err := run(t, tool, `{"query":"cafe","near":{"lat":52.52,"lon":13.405},"radius":0.5,"limit":5}`)
		require.NoError(t, err)
		assert.Len(t, *queries, 3)
		assert.Len(t, result.Places, 5)
	})
}
