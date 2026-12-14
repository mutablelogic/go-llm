//go:build !client

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"uuid"

	// Packages
	heartbeat "github.com/mutablelogic/go-llm/heartbeat"
	memoryschema "github.com/mutablelogic/go-llm/memory/schema"
	registry "github.com/mutablelogic/go-llm/registry"
	registryschema "github.com/mutablelogic/go-llm/registry/schema"
	assert "github.com/stretchr/testify/assert"
	require "github.com/stretchr/testify/require"
)

// syncBuffer is a buffer which is safe to write at once, as logs are
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func Test_MovedEvent(t *testing.T) {
	var logged syncBuffer
	logger := slog.New(slog.NewTextHandler(&logged, nil))
	move := memoryschema.Move{Session: uuid.New(), From: "Mitte, Berlin, Germany", To: "Alfama, Lisbon, Portugal", Position: memoryschema.Position{Lat: 38.71, Lon: -9.13}, Timezone: "Europe/Lisbon", Source: "browser"}
	var details memoryschema.Details
	require.NoError(t, details.Set(memoryschema.FieldName, &memoryschema.Detail{Value: "David"}))

	t.Run("Run", func(t *testing.T) {
		// The position agent runs, in the background, in the session of the
		// location source, for the session, without the heartbeats' tools,
		// with the move, and what the system says of the person
		release := make(chan struct{})
		ran := make(chan registryschema.RunEventRequest, 2)
		var ids []uuid.UUID
		moved := movedEvent(func(_ context.Context, id uuid.UUID, req registryschema.RunEventRequest) error {
			ids = append(ids, id)
			ran <- req
			<-release
			return nil
		}, logger)
		moved(t.Context(), move, details)
		var req registryschema.RunEventRequest
		select {
		case req = <-ran:
		case <-time.After(5 * time.Second):
			t.Fatal("not run")
		}
		assert.Equal(t, move.Session, req.Session)
		assert.Equal(t, positionAgent, req.Agent)
		assert.Equal(t, positionSource, req.Source)
		assert.Equal(t, []string{heartbeat.Name, "memory:set_detail"}, req.Without)
		assert.Equal(t, "In Alfama, Lisbon, Portugal", req.Title)
		assert.Equal(t, registryschema.EventRequest{Session: move.Session, Source: positionSource}.RunID(), ids[0])
		var input struct {
			Move    map[string]any `json:"move"`
			Context string         `json:"context"`
		}
		require.NoError(t, json.Unmarshal(req.Input, &input))
		assert.Equal(t, map[string]any{"from": "Mitte, Berlin, Germany", "to": "Alfama, Lisbon, Portugal", "position": map[string]any{"lat": 38.71, "lon": -9.13}, "timezone": "Europe/Lisbon", "source": "browser"}, input.Move)
		assert.Contains(t, input.Context, "Person's name: David")

		// Another move of the session, while it runs, isn't run
		moved(t.Context(), move, details)
		close(release)
		select {
		case <-ran:
			t.Fatal("run twice")
		case <-time.After(100 * time.Millisecond):
		}
	})

	t.Run("NoRegistry", func(t *testing.T) {
		// Without the registry, it's logged, and the position is set
		// regardless
		var events atomic.Pointer[registry.Registry]
		movedEvent(runEventWith(&events, logger), logger)(t.Context(), move, details)
		assert.Eventually(t, func() bool {
			return bytes.Contains([]byte(logged.String()), []byte("registry isn't running"))
		}, 5*time.Second, 10*time.Millisecond)
	})
}
