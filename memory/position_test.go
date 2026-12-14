package memory_test

import (
	"context"
	"errors"
	"testing"
	"time"
	"uuid"

	// Packages
	llm "github.com/mutablelogic/go-llm"
	memory "github.com/mutablelogic/go-llm/memory"
	schema "github.com/mutablelogic/go-llm/memory/schema"
	broadcaster "github.com/mutablelogic/go-server/broadcaster"
	eventschema "github.com/mutablelogic/go-server/broadcaster/schema"
	assert "github.com/stretchr/testify/assert"
	require "github.com/stretchr/testify/require"
)

// lookup names places, and finds time zones, or fails, and counts what it's
// asked
type lookup struct {
	place, zone string
	lat, lon    float64
	err         error
	calls       int
	onPlace     func() // Called when a place is named, or found
}

func (l *lookup) PositionOf(context.Context, string) (float64, float64, error) {
	l.calls++
	if l.onPlace != nil {
		l.onPlace()
	}
	return l.lat, l.lon, l.err
}

func (l *lookup) PlaceAt(context.Context, float64, float64) (string, error) {
	l.calls++
	if l.onPlace != nil {
		l.onPlace()
	}
	return l.place, l.err
}

func (l *lookup) TimezoneAt(context.Context, float64, float64) (string, error) {
	l.calls++
	return l.zone, l.err
}

// newPositionMemory returns a memory with the lookup, and a clock, which is
// at the time
func newPositionMemory(t *testing.T, l memory.Lookup, now time.Time, opts ...memory.Opt) *memory.Memory {
	t.Helper()
	m, err := memory.New(t.Context(), memory.NewStore(), append([]memory.Opt{memory.WithLookup(l)}, opts...)...)
	require.NoError(t, err)
	memory.SetClock(m, func() time.Time { return now })
	return m
}

var (
	berlin = at(52.5163, 13.3777, "browser")
	noon   = time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)
)

// at returns a request for the coordinates, from the source
func at(lat, lon float64, source string) schema.PositionRequest {
	return schema.PositionRequest{Lat: &lat, Lon: &lon, Source: source}
}

func Test_SetPosition(t *testing.T) {
	t.Run("Lookup", func(t *testing.T) {
		// The location is the place, with the position, rounded, where it
		// came from, and when, and the time zone is the one there
		l := &lookup{place: "Mitte, Berlin, Germany", zone: "Europe/Berlin"}
		m := newPositionMemory(t, l, noon)
		details, err := m.SetPosition(t.Context(), berlin)
		require.NoError(t, err)
		assert.Equal(t, &schema.Detail{Value: "Mitte, Berlin, Germany", Position: &schema.Position{Lat: 52.52, Lon: 13.38}, Source: "browser", Modified: noon}, details.Location)
		assert.Equal(t, &schema.Detail{Value: "Europe/Berlin", Source: "browser", Modified: noon}, details.Timezone)
		assert.Equal(t, details, m.Details())
		assert.Equal(t, 2, l.calls)

		// A time zone which is given isn't looked up
		l.calls = 0
		req := berlin
		req.Timezone = "Europe/Paris"
		details, err = m.SetPosition(t.Context(), req)
		require.NoError(t, err)
		assert.Equal(t, "Europe/Paris", details.Timezone.Value)
		assert.Equal(t, 1, l.calls)
	})

	t.Run("Unknown", func(t *testing.T) {
		// When the place can't be named, the location is the coordinates,
		// and the time zone isn't set, when it can't be found
		m := newPositionMemory(t, &lookup{err: errors.New("down")}, noon)
		details, err := m.SetPosition(t.Context(), berlin)
		require.NoError(t, err)
		assert.Equal(t, "52.52, 13.38", details.Location.Value)
		assert.Nil(t, details.Timezone)

		// Nor when the time zone it finds isn't one
		m = newPositionMemory(t, &lookup{place: "Somewhere", zone: "Nowhere"}, noon)
		details, err = m.SetPosition(t.Context(), berlin)
		require.NoError(t, err)
		assert.Equal(t, "Somewhere", details.Location.Value)
		assert.Nil(t, details.Timezone)
	})

	t.Run("Declined", func(t *testing.T) {
		// A location which is declined isn't set, and the position isn't
		// looked up, but a time zone which is given is set
		l := &lookup{place: "Mitte, Berlin, Germany", zone: "Europe/Berlin"}
		m := newPositionMemory(t, l, noon)
		_, err := m.SetDetail(t.Context(), schema.FieldLocation, &schema.Detail{Declined: true})
		require.NoError(t, err)
		details, err := m.SetPosition(t.Context(), berlin)
		require.NoError(t, err)
		assert.True(t, details.Location.Declined)
		assert.Nil(t, details.Location.Position)
		assert.Nil(t, details.Timezone)
		assert.Zero(t, l.calls)
		req := berlin
		req.Timezone = "Europe/Berlin"
		details, err = m.SetPosition(t.Context(), req)
		require.NoError(t, err)
		assert.Equal(t, "Europe/Berlin", details.Timezone.Value)
		assert.Zero(t, l.calls)

		// A time zone which is declined isn't set, nor looked up
		l = &lookup{place: "Mitte, Berlin, Germany", zone: "Europe/Berlin"}
		m = newPositionMemory(t, l, noon)
		_, err = m.SetDetail(t.Context(), schema.FieldTimezone, &schema.Detail{Declined: true})
		require.NoError(t, err)
		details, err = m.SetPosition(t.Context(), req)
		require.NoError(t, err)
		assert.Equal(t, "Mitte, Berlin, Germany", details.Location.Value)
		assert.True(t, details.Timezone.Declined)
		assert.Equal(t, 1, l.calls)
	})

	t.Run("Invalid", func(t *testing.T) {
		l := &lookup{place: "Somewhere"}
		m := newPositionMemory(t, l, noon)
		zone := at(0, 0, "")
		zone.Timezone = "Nowhere"
		for _, req := range []schema.PositionRequest{
			at(91, 0, ""),
			at(0, -181, ""),
			{Lat: berlin.Lat},
			{Lon: berlin.Lon},
			{},
			zone,
		} {
			_, err := m.SetPosition(t.Context(), req)
			assert.ErrorIs(t, err, llm.ErrBadParameter, req)
		}
		assert.Zero(t, l.calls)
		assert.Equal(t, schema.Details{}, m.Details())

		// Coordinates of zero are coordinates
		details, err := m.SetPosition(t.Context(), at(0, 0, ""))
		require.NoError(t, err)
		assert.Equal(t, &schema.Position{}, details.Location.Position)
	})

	t.Run("DeclinedWhileLookingUp", func(t *testing.T) {
		// A time zone, or location, which is declined while the place is
		// looked up, isn't sent the position after
		for _, field := range []schema.Field{schema.FieldTimezone, schema.FieldLocation} {
			l := &lookup{place: "Mitte, Berlin, Germany", zone: "Europe/Berlin", lat: 1, lon: 1}
			m := newPositionMemory(t, l, noon)
			l.onPlace = func() {
				_, err := m.SetDetail(context.Background(), field, &schema.Detail{Declined: true})
				require.NoError(t, err)
			}
			details, err := m.SetPosition(t.Context(), berlin)
			require.NoError(t, err)
			assert.Equal(t, 1, l.calls, field)
			assert.True(t, details.Get(field).Declined, field)

			// And a location which is said
			if field == schema.FieldLocation {
				continue
			}
			l = &lookup{zone: "Europe/Lisbon", lat: 38.72, lon: -9.14}
			m = newPositionMemory(t, l, noon)
			l.onPlace = func() {
				_, err := m.SetDetail(context.Background(), field, &schema.Detail{Declined: true})
				require.NoError(t, err)
			}
			details, err = m.SetDetail(t.Context(), schema.FieldLocation, &schema.Detail{Value: "Lisbon"})
			require.NoError(t, err)
			assert.Equal(t, 1, l.calls)
			assert.True(t, details.Timezone.Declined)
		}
	})

	t.Run("Events", func(t *testing.T) {
		// The location is updated each time, as when it was set changes,
		// but the time zone only when it does
		b := broadcaster.New()
		ch := make(chan eventschema.Change, 16)
		ctx, cancel := context.WithCancel(t.Context())
		done, err := b.Watch(ctx, eventschema.ChangeFilter{}, ch)
		require.NoError(t, err)
		defer func() {
			cancel()
			assert.NoError(t, <-done)
		}()
		m := newPositionMemory(t, &lookup{place: "Mitte, Berlin, Germany", zone: "Europe/Berlin"}, noon, memory.WithBroadcaster(b))
		for range 2 {
			_, err := m.SetPosition(t.Context(), berlin)
			require.NoError(t, err)
		}
		var events []string
		for len(ch) > 0 {
			event := <-ch
			events = append(events, string(event.Action)+" "+event.Row)
		}
		assert.Equal(t, []string{"create location", "create timezone", "update location"}, events)
	})

	t.Run("SetDetail", func(t *testing.T) {
		// A location which is said has the coordinates of its place, with no
		// source, and its time zone, when the person's isn't known
		l := &lookup{lat: 38.7223, lon: -9.1393, zone: "Europe/Lisbon"}
		m := newPositionMemory(t, l, noon)
		details, err := m.SetDetail(t.Context(), schema.FieldLocation, &schema.Detail{Value: " Lisbon "})
		require.NoError(t, err)
		assert.Equal(t, &schema.Detail{Value: "Lisbon", Position: &schema.Position{Lat: 38.72, Lon: -9.14}, Modified: noon}, details.Location)
		assert.Equal(t, &schema.Detail{Value: "Europe/Lisbon", Modified: noon}, details.Timezone)
		assert.Equal(t, 2, l.calls)
		assert.Contains(t, m.SystemPrompt(), "is in Lisbon. Its coordinates, looked up from its name, are 38.72, -9.14, which are the place's, not exactly theirs. To show where they are on a map, link the place to its coordinates, as a geo URI, such as [the place](geo:38.72,-9.14).")

		// Another doesn't change a time zone which is known
		l.calls = 0
		details, err = m.SetDetail(t.Context(), schema.FieldLocation, &schema.Detail{Value: "Porto"})
		require.NoError(t, err)
		assert.Equal(t, "Porto", details.Location.Value)
		assert.Equal(t, "Europe/Lisbon", details.Timezone.Value)
		assert.Equal(t, 1, l.calls)

		// The location which is known keeps its coordinates, so a position
		// which was shared isn't replaced, and isn't looked up
		l = &lookup{place: "Mitte, Berlin, Germany", zone: "Europe/Berlin", lat: 1, lon: 1}
		m = newPositionMemory(t, l, noon)
		shared, err := m.SetPosition(t.Context(), berlin)
		require.NoError(t, err)
		l.calls = 0
		details, err = m.SetDetail(t.Context(), schema.FieldLocation, &schema.Detail{Value: "Mitte, Berlin, Germany"})
		require.NoError(t, err)
		assert.Equal(t, shared, details)
		assert.Zero(t, l.calls)

		// When it can't be found, or without a lookup, it's as it was said
		m = newPositionMemory(t, &lookup{err: errors.New("down")}, noon)
		details, err = m.SetDetail(t.Context(), schema.FieldLocation, &schema.Detail{Value: "Paris"})
		require.NoError(t, err)
		assert.Equal(t, &schema.Detail{Value: "Paris", Modified: noon}, details.Location)
		assert.Nil(t, details.Timezone)
		plain := newMemory(t, noon)
		details, err = plain.SetDetail(t.Context(), schema.FieldLocation, &schema.Detail{Value: "Paris"})
		require.NoError(t, err)
		assert.Nil(t, details.Location.Position)

		// Other details, and a location which is declined, aren't looked up
		l = &lookup{lat: 1, lon: 1}
		m = newPositionMemory(t, l, noon)
		_, err = m.SetDetail(t.Context(), schema.FieldName, &schema.Detail{Value: "David"})
		require.NoError(t, err)
		_, err = m.SetDetail(t.Context(), schema.FieldLocation, &schema.Detail{Declined: true})
		require.NoError(t, err)
		assert.Zero(t, l.calls)
	})

	t.Run("SystemPrompt", func(t *testing.T) {
		// The coordinates, where they came from, and when, in the person's
		// time zone
		m := newPositionMemory(t, &lookup{place: "Mitte, Berlin, Germany", zone: "Europe/Berlin"}, noon)
		_, err := m.SetPosition(t.Context(), berlin)
		require.NoError(t, err)
		prompt := m.SystemPrompt()
		assert.Contains(t, prompt, "is in Mitte, Berlin, Germany. Their coordinates, to about a kilometre, are 52.52, 13.38, shared from browser at 2026-12-14 13:00 CET. To show where they are on a map, link the place to its coordinates, as a geo URI, such as [the place](geo:52.52,13.38).")

		// Without a position, there's none
		m = newMemory(t, noon)
		_, err = m.SetDetail(t.Context(), schema.FieldLocation, &schema.Detail{Value: "Paris"})
		require.NoError(t, err)
		assert.NotContains(t, m.SystemPrompt(), "coordinates")
	})
}

func Test_SetDetailUnchanged(t *testing.T) {
	// A detail which is set again, as it is, keeps when it was set, as it's
	// stored, which is what's returned
	now := noon
	m, err := memory.New(t.Context(), memory.NewStore())
	require.NoError(t, err)
	memory.SetClock(m, func() time.Time { return now })
	_, err = m.SetDetail(t.Context(), schema.FieldName, &schema.Detail{Value: "David"})
	require.NoError(t, err)
	now = noon.Add(time.Hour)
	details, err := m.SetDetail(t.Context(), schema.FieldName, &schema.Detail{Value: " David "})
	require.NoError(t, err)
	assert.Equal(t, noon, details.Name.Modified)
	assert.Equal(t, m.Details(), details)
}

func Test_Moved(t *testing.T) {
	session := uuid.MustParse("3b241101-e2bb-4255-8caf-4136c566a962")
	shared := func(req schema.PositionRequest) schema.PositionRequest {
		req.Session = session
		return req
	}

	t.Run("Places", func(t *testing.T) {
		// A position shared in a session, in another place, is told, with
		// the place before, and the time zone, and the same place isn't
		var moves []schema.Move
		l := &lookup{place: "Mitte, Berlin, Germany", zone: "Europe/Berlin"}
		m := newPositionMemory(t, l, noon, memory.WithMoved(func(_ context.Context, move schema.Move, _ schema.Details) {
			moves = append(moves, move)
		}))
		_, err := m.SetPosition(t.Context(), shared(berlin))
		require.NoError(t, err)
		_, err = m.SetPosition(t.Context(), shared(berlin))
		require.NoError(t, err)
		l.place, l.zone = "Alfama, Lisbon, Portugal", "Europe/Lisbon"
		_, err = m.SetPosition(t.Context(), shared(at(38.71, -9.13, "telegram")))
		require.NoError(t, err)
		assert.Equal(t, []schema.Move{
			{Session: session, To: "Mitte, Berlin, Germany", Position: schema.Position{Lat: 52.52, Lon: 13.38}, Timezone: "Europe/Berlin", Source: "browser"},
			{Session: session, From: "Mitte, Berlin, Germany", To: "Alfama, Lisbon, Portugal", Position: schema.Position{Lat: 38.71, Lon: -9.13}, Timezone: "Europe/Lisbon", Source: "telegram"},
		}, moves)
	})

	t.Run("Unshared", func(t *testing.T) {
		// A position which isn't shared in a session, or whose location is
		// declined, isn't told
		var moves []schema.Move
		m := newPositionMemory(t, &lookup{place: "Mitte, Berlin, Germany"}, noon, memory.WithMoved(func(_ context.Context, move schema.Move, _ schema.Details) {
			moves = append(moves, move)
		}))
		_, err := m.SetPosition(t.Context(), berlin)
		require.NoError(t, err)
		_, err = m.SetDetail(t.Context(), schema.FieldLocation, &schema.Detail{Declined: true})
		require.NoError(t, err)
		_, err = m.SetPosition(t.Context(), shared(at(38.71, -9.13, "browser")))
		require.NoError(t, err)
		assert.Empty(t, moves)
	})

	t.Run("Invalid", func(t *testing.T) {
		_, err := memory.New(t.Context(), memory.NewStore(), memory.WithMoved(nil))
		assert.ErrorIs(t, err, llm.ErrBadParameter)
	})
}
