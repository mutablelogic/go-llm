package messaging

import (
	"testing"

	// Packages
	assert "github.com/stretchr/testify/assert"
)

func Test_Places(t *testing.T) {
	// Links to geo URIs are links to OpenStreetMap, and the first three
	// places, once each, are found, with their names as plain text
	text, found := places("Try [**Livraria Lello**](geo:41.1469,-8.6115;u=35), or [Bolhão](geo:41.1489,-8.6067?q=market), [Lello again](geo:41.1469,-8.6115), [C](geo:1,2), [D](geo:3,4), and [nowhere](geo:91,0), or [a site](https://example.com).")
	assert.Equal(t, "Try [**Livraria Lello**](https://www.openstreetmap.org/?mlat=41.1469&mlon=-8.6115#map=17/41.1469/-8.6115), or [Bolhão](https://www.openstreetmap.org/?mlat=41.1489&mlon=-8.6067#map=17/41.1489/-8.6067), [Lello again](https://www.openstreetmap.org/?mlat=41.1469&mlon=-8.6115#map=17/41.1469/-8.6115), [C](https://www.openstreetmap.org/?mlat=1&mlon=2#map=17/1/2), [D](https://www.openstreetmap.org/?mlat=3&mlon=4#map=17/3/4), and [nowhere](geo:91,0), or [a site](https://example.com).", text)
	assert.Equal(t, []Place{
		{Name: "Livraria Lello", Lat: 41.1469, Lon: -8.6115},
		{Name: "Bolhão", Lat: 41.1489, Lon: -8.6067},
		{Name: "C", Lat: 1, Lon: 2},
	}, found)

	// Titled and reference links are links, and code isn't
	text, found = places("[Lello](geo:41.1469,-8.6115 \"A bookshop\"), [Bolhão][b], `[C](geo:1,2)`\n\n```\n[D](geo:3,4)\n```\n\n[b]: geo:41.1489,-8.6067\n")
	assert.Equal(t, "[Lello](https://www.openstreetmap.org/?mlat=41.1469&mlon=-8.6115#map=17/41.1469/-8.6115 \"A bookshop\"), [Bolhão][b], `[C](geo:1,2)`\n\n```\n[D](geo:3,4)\n```\n\n[b]: https://www.openstreetmap.org/?mlat=41.1489&mlon=-8.6067#map=17/41.1489/-8.6067\n", text)
	assert.Equal(t, []Place{
		{Name: "Lello", Lat: 41.1469, Lon: -8.6115},
		{Name: "Bolhão", Lat: 41.1489, Lon: -8.6067},
	}, found)

	// A geo URI in code is code, even when a link has it too
	text, _ = places("[C](geo:1,2) is `geo:1,2`")
	assert.Equal(t, "[C](https://www.openstreetmap.org/?mlat=1&mlon=2#map=17/1/2) is `geo:1,2`", text)

	// Text without them is as it is
	text, found = places("No places here.")
	assert.Equal(t, "No places here.", text)
	assert.Empty(t, found)
}
