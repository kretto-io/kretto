package main

import (
	"bytes"
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kretto-io/kretto/version"
)

// TestNewVersionCmd checks the version command: structure and version output.
//
// Scenarios:
// 1. The command has Use="version"
// 2. The output contains release/commit/build-time/build-tag from the version package
func TestNewVersionCmd(t *testing.T) {
	cmd := newVersionCmd()
	require.NotNil(t, cmd)
	assert.Equal(t, "version", cmd.Use)

	buf := &bytes.Buffer{}
	cmd.SetOut(buf)
	cmd.SetArgs([]string{})

	err := cmd.Execute()
	require.NoError(t, err)

	expected := fmt.Sprintf("krettoctl version %s (commit %s, built %s, build %s)\n",
		version.Release, version.Commit, version.BuildTime, version.BuildTag)
	assert.Equal(t, expected, buf.String())
}
