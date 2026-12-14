package main

import (
	"testing"

	// Packages
	kong "github.com/alecthomas/kong"
	require "github.com/stretchr/testify/require"
)

func Test_CLI(t *testing.T) {
	// The commands, and their flags, can be parsed, such as an enum, which
	// needs a default, or to be required, which kong otherwise panics on, as
	// the command starts. The variables are those which go-server's cmd.Main
	// sets
	_, err := kong.New(&CLI{}, kong.Name("llm"), kong.Vars{
		"version":         "0.0.0",
		"EXECUTABLE_NAME": "llm",
		"ENV_NAME":        "LLM",
	})
	require.NoError(t, err)
}
