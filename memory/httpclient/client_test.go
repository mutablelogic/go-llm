package httpclient_test

import (
	"testing"

	// Packages
	memory "github.com/mutablelogic/go-llm/memory"
	httpclient "github.com/mutablelogic/go-llm/memory/httpclient"
	httphandler "github.com/mutablelogic/go-llm/memory/httphandler"
	schema "github.com/mutablelogic/go-llm/memory/schema"
	test "github.com/mutablelogic/go-llm/registry/test"
	httprouter "github.com/mutablelogic/go-server/pkg/httprouter"
	types "github.com/mutablelogic/go-server/pkg/types"
	assert "github.com/stretchr/testify/assert"
	require "github.com/stretchr/testify/require"
)

func Test_Client(t *testing.T) {
	ctx := t.Context()
	m, err := memory.New(ctx, memory.NewStore())
	require.NoError(t, err)
	server := test.NewServerFunc(t, func(router *httprouter.Router) error {
		return httphandler.RegisterHandlers(m, router)
	})
	c, err := httpclient.New(server.URL + test.Prefix)
	require.NoError(t, err)

	details, err := c.GetDetails(ctx)
	require.NoError(t, err)
	assert.Equal(t, schema.Details{}, *details)

	details, err = c.SetDetail(ctx, schema.FieldAssistant, schema.Detail{Value: "Nano"})
	require.NoError(t, err)
	assert.True(t, details.Assistant.Equal(&schema.Detail{Value: "Nano"}), details.Assistant)
	assert.False(t, details.Assistant.Modified.IsZero())
	details, err = c.SetDetail(ctx, schema.FieldLocation, schema.Detail{Declined: true})
	require.NoError(t, err)
	assert.True(t, details.Location.Equal(&schema.Detail{Declined: true}), details.Location)

	details, err = c.ForgetDetail(ctx, schema.FieldAssistant)
	require.NoError(t, err)
	assert.Nil(t, details.Assistant)
	assert.Equal(t, m.Details(), *details)

	_, err = c.SetDetail(ctx, schema.FieldTimezone, schema.Detail{Value: "Nowhere"})
	assert.Error(t, err)

	// A position, whose location is declined, sets only the time zone
	details, err = c.SetPosition(ctx, schema.PositionRequest{Lat: types.Ptr(52.5163), Lon: types.Ptr(13.3777), Timezone: "Europe/Berlin", Source: "browser"})
	require.NoError(t, err)
	assert.True(t, details.Location.Declined)
	require.NotNil(t, details.Timezone)
	assert.Equal(t, "Europe/Berlin", details.Timezone.Value)
	assert.Equal(t, "browser", details.Timezone.Source)
	_, err = c.SetPosition(ctx, schema.PositionRequest{Lat: types.Ptr(91.0), Lon: types.Ptr(0.0)})
	assert.Error(t, err)
}
