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

// TestOpenAPI_RoutesMatchSpec keeps the generated api/openapi/switchyard.yaml
// and the route table in step: each "METHOD /path" is in both or neither.
// When it fails, a route has no swag comment, or make docs was not run.
// Internal routes (GET /metrics) are not part of the API and not in it.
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
	table := routes(Controllers{Admin: &AdminController{auth: &AdminAuth{}}, Ledger: &LedgerController{}})
	served := make([]string, 0, len(table))
	for _, r := range table {
		if !r.Internal {
			served = append(served, r.Method+" "+r.Path)
		}
	}
	slices.Sort(documented)
	slices.Sort(served)
	assert.Equal(t, served, documented)
}
