//go:build !client

package main

import (
	"context"
	"encoding/json"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"uuid"

	// Packages
	llm "github.com/mutablelogic/go-llm"
	heartbeat "github.com/mutablelogic/go-llm/heartbeat"
	memory "github.com/mutablelogic/go-llm/memory"
	memoryschema "github.com/mutablelogic/go-llm/memory/schema"
	messaging "github.com/mutablelogic/go-llm/messaging"
	messagingschema "github.com/mutablelogic/go-llm/messaging/schema"
	registry "github.com/mutablelogic/go-llm/registry"
	registryschema "github.com/mutablelogic/go-llm/registry/schema"
	toolschema "github.com/mutablelogic/go-llm/toolkit/schema"
)

///////////////////////////////////////////////////////////////////////////////
// TYPES

// runEventFunc runs the event, in the session with the identifier, as the
// registry's RunEvent does
type runEventFunc func(context.Context, uuid.UUID, registryschema.RunEventRequest) error

///////////////////////////////////////////////////////////////////////////////
// GLOBALS

const (
	// positionAgent is the built-in agent which handles the person being in
	// another place
	positionAgent = "position"

	// positionSource is the source of the events of the person being in
	// another place, so those of a conversation run in one session
	positionSource = "location"
)

///////////////////////////////////////////////////////////////////////////////
// PRIVATE FUNCTIONS

// movedEvent returns what runs the position agent, as an event of the
// session a position was shared in, when the person is in another place, in
// the background, so the position's request isn't kept waiting, with the
// session's tools, apart from the heartbeats', and setting details, as the
// location and time zone are set already, and whose reply is delivered
// to the session. A session's move isn't run while one of its moves is, as
// where they are now is in the context of what's running. A run which fails
// is logged, as the position is set regardless.
func movedEvent(run runEventFunc, logger *slog.Logger) memory.MovedFunc {
	var running sync.Map
	return func(ctx context.Context, move memoryschema.Move, details memoryschema.Details) {
		if _, busy := running.LoadOrStore(move.Session, struct{}{}); busy {
			logger.DebugContext(ctx, "position agent running already", "session", move.Session)
			return
		}
		now := time.Now()
		input, err := json.Marshal(map[string]any{
			"move":    move,
			"context": strings.Join(eventContext(now, details), "\n"),
		})
		if err != nil {
			running.Delete(move.Session)
			logger.WarnContext(ctx, "position agent", "session", move.Session, "error", err)
			return
		}
		id := registryschema.EventRequest{Session: move.Session, Source: positionSource}.RunID()
		req := registryschema.RunEventRequest{
			Session: move.Session,
			Agent:   positionAgent,
			Input:   input,
			Without: []string{heartbeat.Name, memory.Name + toolschema.ToolSeparator + "set_detail"},
			Title:   "In " + move.To,
			Source:  positionSource,
			Fired:   now,
		}
		go func(ctx context.Context) {
			defer running.Delete(move.Session)
			if err := run(ctx, id, req); err != nil {
				logger.WarnContext(ctx, "position agent", "session", move.Session, "error", err)
			}
		}(context.WithoutCancel(ctx))
	}
}

// runEventWith returns what runs an event with the registry, once it's
// made, or fails, before it is
func runEventWith(events *atomic.Pointer[registry.Registry], logger *slog.Logger) runEventFunc {
	return func(ctx context.Context, id uuid.UUID, req registryschema.RunEventRequest) error {
		r := events.Load()
		if r == nil {
			return llm.ErrServiceUnavailable.With("registry isn't running")
		}
		response, err := r.RunEvent(ctx, id, req, nil)
		if err != nil {
			return err
		}
		logger.InfoContext(ctx, "position agent run", "session", req.Session, "event", response.Session.ID, "reply", string(response.Run.Reply))
		return nil
	}
}

// sharePosition returns what sets where the person is, from a position
// shared in a chat, for the chat's session, from its provider, such as
// telegram, which runs the position agent, when it's another place
func sharePosition(mem *memory.Memory) messaging.PositionFunc {
	return func(ctx context.Context, channel messagingschema.Channel, position messaging.Position) error {
		_, err := mem.SetPosition(ctx, memoryschema.PositionRequest{
			Lat:     &position.Lat,
			Lon:     &position.Lon,
			Source:  channel.Provider,
			Session: channel.Session,
		})
		return err
	}
}
