package geo

import (
	"cmp"
	"context"
	"encoding/json"
	"math"
	"slices"
	"strings"

	// Packages
	llm "github.com/mutablelogic/go-llm"
	toolkit "github.com/mutablelogic/go-llm/toolkit"
	httpclient "github.com/mutablelogic/go-llm/toolkit/openstreetmap/httpclient"
	jsonschema "github.com/mutablelogic/go-server/pkg/jsonschema"
	types "github.com/mutablelogic/go-server/pkg/types"
)

////////////////////////////////////////////////////////////////////////////////
// TYPES

type search struct {
	toolkit.Base
	client *httpclient.Client
}

type reverse struct {
	toolkit.Base
	client *httpclient.Client
}

var _ llm.Tool = (*search)(nil)
var _ llm.Tool = (*reverse)(nil)

// SearchRequest is the places which are searched for, anywhere, or near
// coordinates
type SearchRequest struct {
	Query        string   `json:"query" help:"What's searched for: a place's name, an address, or a kind of place, such as cafe, or pharmacy, with near"`
	Near         *Point   `json:"near,omitempty" help:"Coordinates the places are near, such as the person's, when they ask what's near them"`
	Radius       float64  `json:"radius,omitempty" help:"Distance from near, in kilometres, up to 50, which is 2 when it isn't given. The person's coordinates are only known to about a kilometre." min:"0" max:"50"`
	CountryCodes []string `json:"countrycodes,omitempty" help:"Countries the places are in, by their ISO 3166-1 alpha-2 codes, such as de"`
	Limit        uint     `json:"limit,omitempty" help:"Most places, up to 10, which is 5 when it isn't given" max:"10"`
	Language     string   `json:"language,omitempty" help:"Language of the names, such as en, or de,en, which is the place's own when it isn't given"`
	Details      bool     `json:"details,omitempty" help:"Whether the places have more of what's known, such as their website, and opening hours"`
}

// nearPlace is a place near coordinates, with its distance, as it is
type nearPlace struct {
	Place
	distance float64
}

// Point is coordinates
type Point struct {
	Lat float64 `json:"lat" help:"Latitude, from -90 to 90" min:"-90" max:"90"`
	Lon float64 `json:"lon" help:"Longitude, from -180 to 180" min:"-180" max:"180"`
}

// Result is the places which were found, and who their data is of, which is
// said where they're shown
type Result struct {
	Places      []Place `json:"places"`
	Attribution string  `json:"attribution"`
}

// Place is a place which was found
type Place struct {
	Name     string            `json:"name,omitempty"`
	Address  string            `json:"address,omitempty"`
	Parts    map[string]string `json:"address_parts,omitempty"`
	Kind     string            `json:"kind,omitempty"`
	Lat      float64           `json:"lat"`
	Lon      float64           `json:"lon"`
	Distance *float64          `json:"distance_km,omitempty"`
	Ref      string            `json:"ref,omitempty"`
	Details  map[string]string `json:"details,omitempty"`
}

////////////////////////////////////////////////////////////////////////////////
// GLOBALS

const (
	defaultRadius = 2.0  // Kilometres from near, when it isn't given
	maxRadius     = 50.0 // Most kilometres from near
	defaultLimit  = 5    // Places, when it isn't given
	maxLimit      = 10   // Most places
	maxRequested  = 40   // Places asked for, of Nominatim, when near, whatever the limit
	narrowings    = 3    // Most searches near, each a quarter of the radius of the one before

	earthRadius = 6371.0 // Kilometres
)

////////////////////////////////////////////////////////////////////////////////
// SEARCH

func (*search) Name() string {
	return "search"
}

func (*search) Description() string {
	return "Find places by name or address, such as a city, a street, or a museum, or places of a kind near coordinates, such as cafes near the person, ordered by distance. Near coordinates, they're the nearest found, not certainly every place. Returns their addresses, coordinates and distances, and with details, their opening hours, websites and access."
}

// InputSchema returns the JSON schema for the tool input
func (*search) InputSchema() *jsonschema.Schema {
	return jsonschema.MustFor[SearchRequest]()
}

// Run the tool with the input
func (s *search) Run(ctx context.Context, input json.RawMessage) (any, error) {
	var req SearchRequest
	if err := unmarshal(input, &req); err != nil {
		return nil, err
	}
	limit := cmp.Or(req.Limit, defaultLimit)
	radius := cmp.Or(req.Radius, defaultRadius)
	switch {
	case strings.TrimSpace(req.Query) == "":
		return nil, llm.ErrBadParameter.With("query is required")
	case req.Limit > maxLimit:
		return nil, llm.ErrBadParameter.Withf("limit is at most %d", maxLimit)
	case req.Radius < 0 || req.Radius > maxRadius:
		return nil, llm.ErrBadParameter.Withf("radius is from 0 to %v kilometres", maxRadius)
	case req.Radius != 0 && req.Near == nil:
		return nil, llm.ErrBadParameter.With("radius needs near")
	}

	request := httpclient.SearchRequest{Query: req.Query, CountryCodes: req.CountryCodes, Limit: limit, Language: req.Language, ExtraTags: req.Details}
	if req.Near == nil {
		toolkit.Logf(ctx, "Searching OpenStreetMap for places")
		found, err := s.client.Search(ctx, &request)
		if err != nil {
			return nil, err
		}
		places := make([]Place, 0, len(found))
		for _, place := range found {
			places = append(places, placeOf(place, false))
		}
		return Result{Places: places, Attribution: httpclient.Attribution}, nil
	}
	if err := validPoint(*req.Near); err != nil {
		return nil, err
	}
	toolkit.Logf(ctx, "Searching OpenStreetMap for places nearby")

	// Nominatim returns at most maxRequested places, ranked by how well known
	// they are, not how near, so when an area has more, the nearest may not
	// be among them. The area is then narrowed, to a quarter of the radius,
	// then a sixteenth, until fewer come back, and the places of each are
	// kept, once each. Nominatim doesn't promise every place in an area, so
	// they're the nearest found, not certainly the nearest.
	var found []nearPlace
	seen := make(map[string]bool)
	for i, r := 0, radius; i < narrowings; i, r = i+1, r/4 {
		places, truncated, err := s.nearby(ctx, request, *req.Near, r)
		if err != nil {
			return nil, err
		}
		for _, place := range places {
			if key := place.Ref; key == "" || !seen[key] {
				seen[key] = true
				found = append(found, place)
			}
		}
		if !truncated {
			break
		}
	}

	// The nearest first, by their distances as they are, not as they're
	// rounded
	slices.SortStableFunc(found, func(a, b nearPlace) int { return cmp.Compare(a.distance, b.distance) })
	if len(found) > int(limit) {
		found = found[:limit]
	}
	places := make([]Place, 0, len(found))
	for _, place := range found {
		places = append(places, place.Place)
	}
	return Result{Places: places, Attribution: httpclient.Attribution}, nil
}

// nearby returns the places within the radius of near, and whether Nominatim
// may have had more than it returned
func (s *search) nearby(ctx context.Context, request httpclient.SearchRequest, near Point, radius float64) ([]nearPlace, bool, error) {
	request.ViewBox, request.Bounded = around(near, radius), true
	request.Limit = maxRequested
	found, err := s.client.Search(ctx, &request)
	if err != nil {
		return nil, false, err
	}
	places := make([]nearPlace, 0, len(found))
	for _, place := range found {
		result := placeOf(place, false)
		exact := distance(near, Point{Lat: result.Lat, Lon: result.Lon})
		if exact > radius {
			continue
		}
		result.Distance = types.Ptr(math.Round(exact*100) / 100)
		places = append(places, nearPlace{Place: result, distance: exact})
	}
	return places, len(found) >= maxRequested, nil
}

////////////////////////////////////////////////////////////////////////////////
// REVERSE

func (*reverse) Name() string {
	return "reverse"
}

func (*reverse) Description() string {
	return "Find the place at coordinates, such as where the person is: its address, and the parts of it, such as its city and country, as detailed as zoom asks for, from a country to a building."
}

// InputSchema returns the JSON schema for the tool input
func (*reverse) InputSchema() *jsonschema.Schema {
	return jsonschema.MustFor[httpclient.ReverseRequest]()
}

// Run the tool with the input
func (r *reverse) Run(ctx context.Context, input json.RawMessage) (any, error) {
	var req httpclient.ReverseRequest
	if err := unmarshal(input, &req); err != nil {
		return nil, err
	}
	toolkit.Logf(ctx, "Finding the place at coordinates, on OpenStreetMap")
	place, err := r.client.Reverse(ctx, &req)
	if err != nil {
		return nil, err
	}
	return Result{Places: []Place{placeOf(*place, true)}, Attribution: httpclient.Attribution}, nil
}

////////////////////////////////////////////////////////////////////////////////
// PRIVATE METHODS

// placeOf returns the place, with the parts of its address, when parts is true
func placeOf(place httpclient.Place, parts bool) Place {
	result := Place{
		Name:    place.Name,
		Address: place.DisplayName,
		Lat:     float64(place.Lat),
		Lon:     float64(place.Lon),
		Ref:     place.Ref(),
		Details: place.ExtraTags,
	}
	if place.Category != "" && place.Type != "" {
		result.Kind = place.Category + "/" + place.Type
	}
	if parts && len(place.Address) > 0 {
		result.Parts = place.Address
	}
	return result
}

// around returns the area within the radius, in kilometres, of the point:
// its latitudes, and the longitudes of the circle's widest part, which is
// nearer the pole than the point, or every longitude, when it reaches a pole.
// The point isn't rounded, as the person's position is, when it's kept, and
// a place's isn't private.
func around(point Point, radius float64) *httpclient.Box {
	angle := radius / earthRadius
	dlat := angle * 180 / math.Pi
	box := &httpclient.Box{
		MinLat: math.Max(point.Lat-dlat, -90),
		MaxLat: math.Min(point.Lat+dlat, 90),
		MinLon: -180,
		MaxLon: 180,
	}
	if box.MinLat > -90 && box.MaxLat < 90 {
		dlon := math.Asin(math.Min(math.Sin(angle)/math.Cos(point.Lat*math.Pi/180), 1)) * 180 / math.Pi
		box.MinLon = math.Max(point.Lon-dlon, -180)
		box.MaxLon = math.Min(point.Lon+dlon, 180)
	}
	return box
}

// distance returns the distance between the points, in kilometres
func distance(a, b Point) float64 {
	lat1, lat2 := a.Lat*math.Pi/180, b.Lat*math.Pi/180
	dlat, dlon := lat2-lat1, (b.Lon-a.Lon)*math.Pi/180
	h := math.Pow(math.Sin(dlat/2), 2) + math.Cos(lat1)*math.Cos(lat2)*math.Pow(math.Sin(dlon/2), 2)
	return 2 * earthRadius * math.Asin(math.Sqrt(math.Min(h, 1)))
}

// validPoint returns ErrBadParameter when the point isn't on Earth
func validPoint(point Point) error {
	if math.IsNaN(point.Lat) || math.Abs(point.Lat) > 90 {
		return llm.ErrBadParameter.With("near's latitude isn't from -90 to 90")
	} else if math.IsNaN(point.Lon) || math.Abs(point.Lon) > 180 {
		return llm.ErrBadParameter.With("near's longitude isn't from -180 to 180")
	}
	return nil
}

// unmarshal decodes the tool input, which may be empty, into v
func unmarshal(input json.RawMessage, v any) error {
	if len(input) == 0 {
		return nil
	}
	if err := json.Unmarshal(input, v); err != nil {
		return llm.ErrBadParameter.Withf("invalid input: %v", err)
	}
	return nil
}
