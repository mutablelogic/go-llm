package memory

import (
	"context"
	"strings"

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
// how recent it is. Returns the details, or ErrBadParameter when the
// position, or the time zone, isn't valid, and the store's errors.
func (m *Memory) SetPosition(ctx context.Context, req schema.PositionRequest) (_ schema.Details, err error) {
	ctx, endSpan := otel.StartSpan(m.tracer, ctx, "memory.SetPosition",
		attribute.String("arg.source", req.Source),
	)
	defer func() { endSpan(err) }()

	position, err := req.Position.Validate()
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
	zoneDeclined := declined(current, schema.FieldTimezone)
	place := position.String()
	if !locationDeclined && m.lookup != nil {
		if name, err := m.lookup.PlaceAt(ctx, position.Lat, position.Lon); err == nil && strings.TrimSpace(name) != "" {
			place = strings.TrimSpace(name)
		}
		if zone == "" && !zoneDeclined {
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
	defer m.mu.Unlock()
	details := clone(m.details)
	now := m.modified()
	var fields []schema.Field
	if !declined(details, schema.FieldLocation) {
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
		return schema.Details{}, err
	}
	return clone(m.details), nil
}

///////////////////////////////////////////////////////////////////////////////
// PRIVATE FUNCTIONS

// declined returns whether the person declined to say the field
func declined(details schema.Details, field schema.Field) bool {
	detail := details.Get(field)
	return detail != nil && detail.Declined
}
