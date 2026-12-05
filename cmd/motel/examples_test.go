// Validates every example topology under docs/examples so documentation
// cannot drift from what the loader, validator, and topology builder accept.
package main

import (
	"io/fs"
	"path/filepath"
	"strings"
	"testing"

	"github.com/andrewh/motel/pkg/synth"
	"github.com/stretchr/testify/require"
)

const examplesDir = "../../docs/examples"

// nonTopologyExampleDirs holds example directories whose YAML files are not
// motel topologies, such as Docker Compose and collector configuration.
var nonTopologyExampleDirs = map[string]bool{
	"compose": true,
}

func exampleTopologies(t *testing.T) []string {
	t.Helper()
	var paths []string
	err := filepath.WalkDir(examplesDir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if nonTopologyExampleDirs[d.Name()] {
				return filepath.SkipDir
			}
			return nil
		}
		if ext := filepath.Ext(path); ext == ".yaml" || ext == ".yml" {
			paths = append(paths, path)
		}
		return nil
	})
	require.NoError(t, err)
	require.NotEmpty(t, paths, "no example topologies found under %s", examplesDir)
	return paths
}

func TestExampleTopologies(t *testing.T) {
	t.Parallel()

	reg, err := loadRegistry("")
	require.NoError(t, err)
	resolver := domainResolver(reg)

	for _, path := range exampleTopologies(t) {
		name := strings.TrimPrefix(filepath.ToSlash(path), examplesDir+"/")
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			cfg, err := synth.LoadConfig(path)
			require.NoError(t, err)
			require.NoError(t, synth.ValidateConfig(cfg))

			topo, err := synth.BuildTopology(cfg, resolver)
			require.NoError(t, err)
			_, err = synth.NewTrafficPattern(cfg.Traffic)
			require.NoError(t, err)
			_, err = synth.BuildScenarios(cfg.Scenarios, topo)
			require.NoError(t, err)
		})
	}
}
