package messaging

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

///////////////////////////////////////////////////////////////////////////////
// TYPES

// Place is a place a message links to, by its coordinates, as a geo URI,
// such as [Livraria Lello](geo:41.1469,-8.6115): its name, which is the
// link's text, its coordinates, and the area it's in, such as its district,
// and city, when it's known
type Place struct {
	Name    string
	Lat     float64
	Lon     float64
	Address string
}

///////////////////////////////////////////////////////////////////////////////
// GLOBALS

// maxPlaces is the most places a message is sent with, so a list of places
// isn't a message for each
const maxPlaces = 3

// geoLink is a Markdown link to a geo URI (RFC 5870), with the link's text,
// and the coordinates, which can have an altitude, and parameters
var geoLink = regexp.MustCompile(`\[([^\]\n]+)\]\(geo:(-?\d{1,2}(?:\.\d+)?),(-?\d{1,3}(?:\.\d+)?)(?:,[-\d.]+)?(?:[;?][^)\s]*)?\)`)

///////////////////////////////////////////////////////////////////////////////
// PRIVATE FUNCTIONS

// places returns the text, with its links to geo URIs as links to the places
// on OpenStreetMap, which every chat can open, and the first few places,
// once each
func places(text string) (string, []Place) {
	var result []Place
	text = geoLink.ReplaceAllStringFunc(text, func(link string) string {
		match := geoLink.FindStringSubmatch(link)
		lat, err1 := strconv.ParseFloat(match[2], 64)
		lon, err2 := strconv.ParseFloat(match[3], 64)
		if err1 != nil || err2 != nil || lat < -90 || lat > 90 || lon < -180 || lon > 180 {
			return match[1]
		}
		place := Place{Name: plainName(match[1]), Lat: lat, Lon: lon}
		if len(result) < maxPlaces && !containsPlace(result, place) {
			result = append(result, place)
		}
		return fmt.Sprintf("[%s](https://www.openstreetmap.org/?mlat=%v&mlon=%v#map=17/%v/%v)", match[1], lat, lon, lat, lon)
	})
	return text, result
}

// containsPlace returns whether the place, by its coordinates, is one of
// the places
func containsPlace(places []Place, place Place) bool {
	for _, p := range places {
		if p.Lat == place.Lat && p.Lon == place.Lon {
			return true
		}
	}
	return false
}

// plainName returns a link's text without its emphasis, or code, as a
// place's name is plain text
func plainName(text string) string {
	return strings.TrimSpace(strings.NewReplacer("**", "", "__", "", "*", "", "`", "").Replace(text))
}
