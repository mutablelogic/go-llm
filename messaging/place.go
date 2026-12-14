package messaging

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"

	// Packages
	goldmark "github.com/yuin/goldmark"
	ast "github.com/yuin/goldmark/ast"
	extension "github.com/yuin/goldmark/extension"
	gtext "github.com/yuin/goldmark/text"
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

// geoURI is a geo URI (RFC 5870), with the coordinates, which can have an
// altitude, and parameters
var geoURI = regexp.MustCompile(`^geo:(-?\d{1,2}(?:\.\d+)?),(-?\d{1,3}(?:\.\d+)?)(?:,[-\d.]+)?(?:[;?]\S*)?$`)

// geoText is what may be a geo URI in Markdown, which is replaced when it's
// the destination of one of its links, and isn't in code
var geoText = regexp.MustCompile(`geo:[^\s)>"']+`)

// markdown parses Markdown, as GitHub's, as replies are written
var markdown = goldmark.New(goldmark.WithExtensions(extension.GFM))

///////////////////////////////////////////////////////////////////////////////
// PRIVATE FUNCTIONS

// places returns the text, with the destinations of its links to geo URIs,
// apart from those in code, as links to the places on OpenStreetMap, which
// every chat can open, and the first few places, once each, by their links'
// text, in the order they're linked
func places(text string) (string, []Place) {
	source := []byte(text)
	doc := markdown.Parser().Parse(gtext.NewReader(source))

	// The links to geo URIs, and the parts of the text which are code
	var result []Place
	destinations := make(map[string]string)
	var code [][2]int
	_ = ast.Walk(doc, func(n ast.Node, entering bool) (ast.WalkStatus, error) {
		if !entering {
			return ast.WalkContinue, nil
		}
		switch n := n.(type) {
		case *ast.CodeSpan:
			for c := n.FirstChild(); c != nil; c = c.NextSibling() {
				if t, ok := c.(*ast.Text); ok {
					code = append(code, [2]int{t.Segment.Start, t.Segment.Stop})
				}
			}
			return ast.WalkSkipChildren, nil
		case *ast.FencedCodeBlock, *ast.CodeBlock, *ast.HTMLBlock:
			lines := n.Lines()
			for i := range lines.Len() {
				line := lines.At(i)
				code = append(code, [2]int{line.Start, line.Stop})
			}
			return ast.WalkSkipChildren, nil
		case *ast.Link:
			destination := string(n.Destination)
			match := geoURI.FindStringSubmatch(destination)
			if match == nil {
				return ast.WalkContinue, nil
			}
			lat, err1 := strconv.ParseFloat(match[1], 64)
			lon, err2 := strconv.ParseFloat(match[2], 64)
			if err1 != nil || err2 != nil || lat < -90 || lat > 90 || lon < -180 || lon > 180 {
				return ast.WalkContinue, nil
			}
			destinations[destination] = fmt.Sprintf("https://www.openstreetmap.org/?mlat=%v&mlon=%v#map=17/%v/%v", lat, lon, lat, lon)
			place := Place{Name: strings.TrimSpace(string(plainText(n, source))), Lat: lat, Lon: lon}
			if len(result) < maxPlaces && !containsPlace(result, place) {
				result = append(result, place)
			}
		}
		return ast.WalkContinue, nil
	})
	if len(destinations) == 0 {
		return text, result
	}

	// The destinations are replaced, where they aren't code
	inCode := func(start, stop int) bool {
		for _, c := range code {
			if start < c[1] && stop > c[0] {
				return true
			}
		}
		return false
	}
	var b strings.Builder
	last := 0
	for _, m := range geoText.FindAllIndex(source, -1) {
		url, ok := destinations[string(source[m[0]:m[1]])]
		if !ok || inCode(m[0], m[1]) {
			continue
		}
		b.Write(source[last:m[0]])
		b.WriteString(url)
		last = m[1]
	}
	b.Write(source[last:])
	return b.String(), result
}

// plainText returns the text of the node, without its emphasis, or links
func plainText(n ast.Node, source []byte) []byte {
	var b []byte
	for c := n.FirstChild(); c != nil; c = c.NextSibling() {
		switch c := c.(type) {
		case *ast.Text:
			b = append(b, c.Segment.Value(source)...)
			if c.SoftLineBreak() || c.HardLineBreak() {
				b = append(b, ' ')
			}
		case *ast.String:
			b = append(b, c.Value...)
		default:
			b = append(b, plainText(c, source)...)
		}
	}
	return b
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
