package memory

import (
	"context"
	"strings"
	"uuid"

	// Packages
	otel "github.com/mutablelogic/go-client/pkg/otel"
	schema "github.com/mutablelogic/go-llm/memory/schema"
	attribute "go.opentelemetry.io/otel/attribute"
)

///////////////////////////////////////////////////////////////////////////////
// TYPES

// Lookup names the place at a position, and finds its time zone, such as
// with a geocoder, and a weather service, which the position is sent to
type Lookup interface {
	// PlaceAt returns the name of the place at the coordinates, such as
	// "Mitte, Berlin, Germany", or an error, such as when nothing can name it
	PlaceAt(ctx context.Context, lat, lon float64) (string, error)

	// TimezoneAt returns the time zone at the coordinates, by its IANA name,
	// such as Europe/Berlin, or an error, such as when nothing can find it
	TimezoneAt(ctx context.Context, lat, lon float64) (string, error)

	// PositionOf returns the coordinates of the place, such as Lisbon, the
	// best known, when there's more than one, or an error, such as when
	// nothing can find it
	PositionOf(ctx context.Context, place string) (lat, lon float64, err error)
}

///////////////////////////////////////////////////////////////////////////////
// PUBLIC METHODS

// SetPosition sets the person's location to the place at the position, which
// is rounded to about a kilometre, first, and kept with it, and their time
// zone to the one given, or the one there, unless they declined to say them.
// The place is named, and the time zone found, by the memory's lookup, when
// it has one, which isn't sent the position when the location is declined,
// and the location is the coordinates, when the place can't be named. The
// location is set, with when it was, even when it's the same, so it's known
// how recent it is. When it's shared in a session, and the place isn't the
// location which was known, the memory's moved function is told. Returns the
// details, or ErrBadParameter when the position, or the time zone, isn't
// valid, and the store's errors.
func (m *Memory) SetPosition(ctx context.Context, req schema.PositionRequest) (_ schema.Details, err error) {
	ctx, endSpan := otel.StartSpan(m.tracer, ctx, "memory.SetPosition",
		attribute.String("arg.source", req.Source),
	)
	defer func() { endSpan(err) }()

	position, err := req.Position()
	if err != nil {
		return schema.Details{}, err
	}
	source := strings.TrimSpace(req.Source)
	zone := strings.TrimSpace(req.Timezone)
	if zone != "" {
		if _, err := (schema.Detail{Value: zone}).Validate(schema.FieldTimezone); err != nil {
			return schema.Details{}, err
		}
	}

	// What's declined isn't looked up, so the position isn't sent anywhere,
	// when the location is
	current := m.Details()
	locationDeclined := declined(current, schema.FieldLocation)
	place := position.String()
	if !locationDeclined && m.lookup != nil {
		if name, err := m.lookup.PlaceAt(ctx, position.Lat, position.Lon); err == nil && strings.TrimSpace(name) != "" {
			place = strings.TrimSpace(name)
		}

		// Either may have been declined while the place was looked up
		current = m.Details()
		if zone == "" && !declined(current, schema.FieldLocation) && !declined(current, schema.FieldTimezone) {
			if name, err := m.lookup.TimezoneAt(ctx, position.Lat, position.Lon); err == nil {
				if _, err := (schema.Detail{Value: name}).Validate(schema.FieldTimezone); err == nil {
					zone = strings.TrimSpace(name)
				}
			}
		}
	}

	// Set them, unless they're declined, as they are now, which they may not
	// have been, while they were looked up
	m.mu.Lock()
	details := clone(m.details)
	now := m.modified()
	var fields []schema.Field
	var move *schema.Move
	if !declined(details, schema.FieldLocation) {
		if req.Session != uuid.Nil() {
			if before := details.Get(schema.FieldLocation); before == nil || before.Value != place {
				move = &schema.Move{Session: req.Session, To: place, Position: position, Source: source}
				if before != nil {
					move.From = before.Value
				}
			}
		}
		if err := details.Set(schema.FieldLocation, &schema.Detail{Value: place, Position: &position, Source: source, Modified: now}); err != nil {
			return schema.Details{}, err
		}
		fields = append(fields, schema.FieldLocation)
	}
	if zone != "" && !declined(details, schema.FieldTimezone) {
		if err := details.Set(schema.FieldTimezone, &schema.Detail{Value: zone, Source: source, Modified: now}); err != nil {
			return schema.Details{}, err
		}
		fields = append(fields, schema.FieldTimezone)
	}
	if err := m.commit(ctx, details, schema.FieldLocation, fields...); err != nil {
		m.mu.Unlock()
		return schema.Details{}, err
	}
	result := clone(m.details)
	m.mu.Unlock()

	// The session it was shared in is told, when it's another place
	if move != nil && m.moved != nil {
		if zone := result.Get(schema.FieldTimezone); zone != nil && !zone.Declined {
			move.Timezone = zone.Value
		}
		m.moved(ctx, *move, clone(result))
	}
	return result, nil
}

///////////////////////////////////////////////////////////////////////////////
// PRIVATE METHODS

// locate returns the location, which is said, rather than shared, with the
// coordinates of its place, which are looked up, and the time zone there,
// when the person's isn't known, or empty. A location which is the one
// which is known keeps its coordinates, and when it was set, so a position
// which was shared isn't replaced by its place's. Nothing is looked up
// without a lookup, and the location is as it was said, when it can't be.
func (m *Memory) locate(ctx context.Context, location schema.Detail) (schema.Detail, string) {
	value := strings.TrimSpace(location.Value)
	current := m.Details()
	if known := current.Get(schema.FieldLocation); known != nil && !known.Declined && known.Value == value {
		return *known, ""
	} else if m.lookup == nil || value == "" {
		return location, ""
	}
	lat, lon, err := m.lookup.PositionOf(ctx, value)
	if err != nil {
		return location, ""
	}
	position, err := schema.Position{Lat: lat, Lon: lon}.Validate()
	if err != nil {
		return location, ""
	}
	location.Position = &position

	// The time zone, when it isn't known, nor the location declined, as
	// they may have become while its place was looked up
	current = m.Details()
	if current.Get(schema.FieldTimezone) != nil || declined(current, schema.FieldLocation) {
		return location, ""
	}
	zone, err := m.lookup.TimezoneAt(ctx, position.Lat, position.Lon)
	if err != nil {
		return location, ""
	} else if _, err := (schema.Detail{Value: zone}).Validate(schema.FieldTimezone); err != nil {
		return location, ""
	}
	return location, strings.TrimSpace(zone)
}

///////////////////////////////////////////////////////////////////////////////
// PRIVATE FUNCTIONS

// declined returns whether the person declined to say the field
func declined(details schema.Details, field schema.Field) bool {
	detail := details.Get(field)
	return detail != nil && detail.Declined
}
