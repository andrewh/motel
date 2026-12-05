// Tests for collector process management that do not need a real collector.
package pipelinetest

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestStartMultiRemovesTempDirWhenStartFails(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("TMPDIR", tmp)

	notExecutable := filepath.Join(t.TempDir(), "otelcol")
	require.NoError(t, os.WriteFile(notExecutable, []byte("not a binary"), 0o600))
	t.Setenv(BinaryEnv, notExecutable)

	sink := NewSink()
	t.Cleanup(sink.Close)

	_, err := StartMulti("", sink)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "start collector")

	entries, err := os.ReadDir(tmp)
	require.NoError(t, err)
	assert.Empty(t, entries, "StartMulti must remove its temporary directory when the collector fails to start")
}
