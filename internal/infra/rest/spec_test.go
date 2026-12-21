package rest

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.yaml.in/yaml/v3"
)

// TestOpenAPI_RoutesMatchSpec keeps api/openapi/switchyard.yaml and the
// served endpoints in step: each is a "METHOD /path" in both or neither.
func TestOpenAPI_RoutesMatchSpec(t *testing.T) {
	t.Parallel()
	data, err := os.ReadFile(filepath.Join("..", "..", "..", "api", "openapi", "switchyard.yaml"))
	require.NoError(t, err)
	var spec struct {
		Paths map[string]map[string]any `yaml:"paths"`
	}
	require.NoError(t, yaml.Unmarshal(data, &spec))

	var documented []string
	for path, operations := range spec.Paths {
		for method := range operations {
			documented = append(documented, strings.ToUpper(method)+" "+path)
		}
	}
	served := endpoints()
	slices.Sort(documented)
	slices.Sort(served)
	assert.Equal(t, served, documented)
}
