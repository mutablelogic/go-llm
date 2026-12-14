package schema

import (
	"math"
	"strconv"
	"strings"
	"time"
	"uuid"

	// Packages
	llm "github.com/mutablelogic/go-llm"
	tui "github.com/mutablelogic/go-server/pkg/tui"
	types "github.com/mutablelogic/go-server/pkg/types"
)

///////////////////////////////////////////////////////////////////////////////
// TYPES

// Field is a detail which the memory keeps, about the person who's being
// talked to, or the assistant, such as their name
type Field string

// Detail is what's known of a field: its value, or that the person declined
// to say it, so it isn't in the system prompt. A field which isn't known,
// as it was never said, or was forgotten, has no detail.
type Detail struct {
	Value    string    `json:"value,omitempty" help:"The detail, such as a name"`
	Declined bool      `json:"declined,omitempty" help:"The person declined to say it, so it isn't in the system prompt"`
	Position *Position `json:"position,omitempty" help:"Coordinates of the location, rounded to about a kilometre, when they were shared"`
	Source   string    `json:"source,omitempty" help:"Where the detail came from, such as browser, or telegram, or none, when the assistant, or the person, set it"`
	Modified time.Time `json:"modified,omitzero" help:"When the detail was set"`
}

// Position is coordinates, rounded to about a kilometre, which is all that's
// kept of where someone is
type Position struct {
	Lat float64 `json:"lat" help:"Latitude, from -90 to 90" min:"-90" max:"90"`
	Lon float64 `json:"lon" help:"Longitude, from -180 to 180" min:"-180" max:"180"`
}

// PositionRequest is where the person is, such as from their browser, or a
// location they shared in a chat, which sets their location, named by the
// place there, and their time zone, unless they declined to say them
type PositionRequest struct {
	Lat      *float64  `json:"lat" help:"Latitude, from -90 to 90" min:"-90" max:"90"`
	Lon      *float64  `json:"lon" help:"Longitude, from -180 to 180" min:"-180" max:"180"`
	Timezone string    `json:"timezone,omitempty" help:"The person's time zone, by its IANA name, such as Europe/Berlin, which is looked up from the coordinates when it isn't given, and can be"`
	Source   string    `json:"source,omitempty" help:"Where the position came from, such as browser, or telegram"`
	Session  uuid.UUID `json:"session,omitzero" help:"Identifier of the session it was shared in, which is told when the person is in another place" optional:""`
}

// Move is the person's position, shared in a session, being in another
// place from the one which was known: the session, the place before, which
// is empty when none was known, or it was declined, the place now, and its
// coordinates, to about a kilometre, the time zone there, when it's known,
// and where the position came from
type Move struct {
	Session  uuid.UUID `json:"-"`
	From     string    `json:"from,omitempty"`
	To       string    `json:"to"`
	Position Position  `json:"position"`
	Timezone string    `json:"timezone,omitempty"`
	Source   string    `json:"source,omitempty"`
}

// Details are the details which the memory keeps, each of which is nil when
// it isn't known
type Details struct {
	Name      *Detail `json:"name,omitempty" help:"The person's name"`
	Assistant *Detail `json:"assistant,omitempty" help:"The assistant's name"`
	Location  *Detail `json:"location,omitempty" help:"Where the person is, such as their city"`
	Timezone  *Detail `json:"timezone,omitempty" help:"The person's time zone, by its IANA name, such as Europe/Berlin"`
	Language  *Detail `json:"language,omitempty" help:"The language the person speaks"`
}

// DetailRow is a field, and its detail, which is nil when it isn't known, as
// a row of a table
type DetailRow struct {
	Field  Field
	Detail *Detail
}

///////////////////////////////////////////////////////////////////////////////
// GLOBALS

const (
	FieldName      Field = "name"
	FieldAssistant Field = "assistant"
	FieldLocation  Field = "location"
	FieldTimezone  Field = "timezone"
	FieldLanguage  Field = "language"
)

// positionPrecision is the places of decimals a position is rounded to, about
// a kilometre
const positionPrecision = 2

// Fields are the fields, in the order they're described
var Fields = []Field{FieldName, FieldAssistant, FieldLocation, FieldTimezone, FieldLanguage}

///////////////////////////////////////////////////////////////////////////////
// PUBLIC FUNCTIONS

// ParseField returns the field with the name, such as location, or
// ErrBadParameter when there's none
func ParseField(name string) (Field, error) {
	field := Field(strings.ToLower(strings.TrimSpace(name)))
	if !field.Valid() {
		return "", llm.ErrBadParameter.Withf("unknown detail %q, which isn't one of %s", name, strings.Join(fieldNames(), ", "))
	}
	return field, nil
}

///////////////////////////////////////////////////////////////////////////////
// PUBLIC METHODS - FIELD

// Valid returns whether the field is one of the fields
func (f Field) Valid() bool {
	for _, field := range Fields {
		if f == field {
			return true
		}
	}
	return false
}

///////////////////////////////////////////////////////////////////////////////
// PUBLIC METHODS - DETAIL

// Validate returns the detail of the field, with its value trimmed, or
// ErrBadParameter when it has a value and is declined, or has neither, or
// its value isn't valid for the field, such as a time zone which isn't known
func (d Detail) Validate(field Field) (Detail, error) {
	d.Value = strings.TrimSpace(d.Value)
	switch {
	case !field.Valid():
		return Detail{}, llm.ErrBadParameter.Withf("unknown detail %q", field)
	case d.Declined && (d.Value != "" || d.Position != nil):
		return Detail{}, llm.ErrBadParameter.Withf("%s is declined, so it can't have a value", field)
	case d.Position != nil && field != FieldLocation:
		return Detail{}, llm.ErrBadParameter.Withf("%s can't have a position", field)
	case d.Declined:
		return d, nil
	case d.Value == "":
		return Detail{}, llm.ErrBadParameter.Withf("%s has no value, and isn't declined", field)
	}
	if field == FieldTimezone {
		if _, err := time.LoadLocation(d.Value); err != nil || d.Value == "Local" {
			return Detail{}, llm.ErrBadParameter.Withf("unknown time zone %q, which must be an IANA name, such as Europe/Berlin", d.Value)
		}
	}
	if d.Position != nil {
		position, err := d.Position.Validate()
		if err != nil {
			return Detail{}, err
		}
		d.Position = &position
	}
	d.Source = strings.TrimSpace(d.Source)
	return d, nil
}

// Equal returns whether the details are the same, apart from when they were
// set, or both nil
func (d *Detail) Equal(other *Detail) bool {
	if d == nil || other == nil {
		return d == other
	}
	a, b := *d, *other
	if (a.Position == nil) != (b.Position == nil) || (a.Position != nil && *a.Position != *b.Position) {
		return false
	}
	a.Position, b.Position = nil, nil
	a.Modified, b.Modified = time.Time{}, time.Time{}
	return a == b
}

///////////////////////////////////////////////////////////////////////////////
// PUBLIC METHODS - POSITION

// Position returns the request's position, rounded to about a kilometre, or
// ErrBadParameter when its latitude, or longitude, is missing, or it isn't on
// Earth
func (r PositionRequest) Position() (Position, error) {
	if r.Lat == nil {
		return Position{}, llm.ErrBadParameter.With("missing latitude")
	} else if r.Lon == nil {
		return Position{}, llm.ErrBadParameter.With("missing longitude")
	}
	return Position{Lat: *r.Lat, Lon: *r.Lon}.Validate()
}

// Validate returns the position, rounded to about a kilometre, or
// ErrBadParameter when it isn't on Earth
func (p Position) Validate() (Position, error) {
	if math.IsNaN(p.Lat) || math.Abs(p.Lat) > 90 {
		return Position{}, llm.ErrBadParameter.With("the latitude isn't from -90 to 90")
	} else if math.IsNaN(p.Lon) || math.Abs(p.Lon) > 180 {
		return Position{}, llm.ErrBadParameter.With("the longitude isn't from -180 to 180")
	}
	scale := math.Pow(10, positionPrecision)
	return Position{Lat: math.Round(p.Lat*scale) / scale, Lon: math.Round(p.Lon*scale) / scale}, nil
}

// String returns the position, such as 52.52, 13.4
func (p Position) String() string {
	return strconv.FormatFloat(p.Lat, 'f', -1, 64) + ", " + strconv.FormatFloat(p.Lon, 'f', -1, 64)
}

///////////////////////////////////////////////////////////////////////////////
// PUBLIC METHODS - DETAILS

// Get returns the detail of the field, or nil when it isn't known
func (d Details) Get(field Field) *Detail {
	if p := d.field(field); p != nil && *p != nil {
		detail := **p
		if detail.Position != nil {
			position := *detail.Position
			detail.Position = &position
		}
		return &detail
	}
	return nil
}

// Set sets the detail of the field, which forgets it, when it's nil, so it
// isn't known. Returns ErrBadParameter when the field, or the detail, isn't
// valid.
func (d *Details) Set(field Field, detail *Detail) error {
	p := d.field(field)
	if p == nil {
		return llm.ErrBadParameter.Withf("unknown detail %q", field)
	} else if detail == nil {
		*p = nil
		return nil
	}
	valid, err := detail.Validate(field)
	if err != nil {
		return err
	}
	*p = &valid
	return nil
}

// Value returns the value of the field, and whether it's known, and not
// declined
func (d Details) Value(field Field) (string, bool) {
	if detail := d.Get(field); detail != nil && !detail.Declined {
		return detail.Value, true
	}
	return "", false
}

// Zone returns the person's time zone, or nil when it isn't known, or
// they declined to say it
func (d Details) Zone() *time.Location {
	if value, ok := d.Value(FieldTimezone); ok {
		if location, err := time.LoadLocation(value); err == nil {
			return location
		}
	}
	return nil
}

// Validate returns ErrBadParameter when a detail isn't valid
func (d Details) Validate() error {
	for _, field := range Fields {
		if detail := d.Get(field); detail != nil {
			if _, err := detail.Validate(field); err != nil {
				return err
			}
		}
	}
	return nil
}

func (d Details) String() string {
	return types.Stringify(d)
}

// Rows returns each field, and its detail, in the order of the fields
func (d Details) Rows() []DetailRow {
	rows := make([]DetailRow, 0, len(Fields))
	for _, field := range Fields {
		rows = append(rows, DetailRow{Field: field, Detail: d.Get(field)})
	}
	return rows
}

///////////////////////////////////////////////////////////////////////////////
// TABLE

func (DetailRow) Header() []string {
	return []string{"Detail", "State", "Value"}
}

func (DetailRow) Width(int) int {
	return 0
}

// Cell returns the field, whether its detail is known, declined, or not
// known, and its value, when it's known
func (r DetailRow) Cell(col int) tui.CellText {
	switch col {
	case 0:
		return string(r.Field)
	case 1:
		switch {
		case r.Detail == nil:
			return "not known"
		case r.Detail.Declined:
			return "declined"
		}
		return "known"
	case 2:
		if r.Detail != nil && r.Detail.Position != nil {
			return r.Detail.Value + " (" + r.Detail.Position.String() + ")"
		} else if r.Detail != nil {
			return r.Detail.Value
		}
	}
	return ""
}

///////////////////////////////////////////////////////////////////////////////
// PRIVATE METHODS

// field returns the field's detail, which can be set, or nil when there's no
// such field
func (d *Details) field(field Field) **Detail {
	switch field {
	case FieldName:
		return &d.Name
	case FieldAssistant:
		return &d.Assistant
	case FieldLocation:
		return &d.Location
	case FieldTimezone:
		return &d.Timezone
	case FieldLanguage:
		return &d.Language
	}
	return nil
}

// fieldNames returns the names of the fields
func fieldNames() []string {
	names := make([]string, 0, len(Fields))
	for _, field := range Fields {
		names = append(names, string(field))
	}
	return names
}
