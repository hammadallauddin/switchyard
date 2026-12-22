package rest

import (
	"bytes"
	"errors"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.yaml.in/yaml/v3"
)

// tavernStage is the part of a Tavern stage that names the endpoint it calls
// and the status it expects.
type tavernStage struct {
	Request struct {
		URL    string `yaml:"url"`
		Method string `yaml:"method"`
	} `yaml:"request"`
	Response struct {
		StatusCode int `yaml:"status_code"`
	} `yaml:"response"`
}

type tavernDoc struct {
	Stages []tavernStage `yaml:"stages"`
}

// TestAcceptance_CoversEveryDocumentedResponse checks, without running them,
// that the YAML acceptance tests in tests/acceptance expect every response
// ("METHOD /path status") in api/openapi/switchyard.yaml, errors included.
// When it fails, add a stage expecting the response it names, or, if no
// running service can be made to give it, add it to notInAcceptance.
func TestAcceptance_CoversEveryDocumentedResponse(t *testing.T) {
	t.Parallel()
	// notInAcceptance lists the documented responses a running service cannot be
	// made to give from outside, with the reason. The unit and e2e tests cover
	// them instead. Anything else the API docs promise needs an acceptance test.
	notInAcceptance := map[string]string{
		"GET /ready 503":                "only while the service shuts down",
		"POST /v1/chat/completions 413": "needs a body over 4 MiB, too big to write in YAML",
		"POST /v1/chat/completions 502": "needs every provider in the model chain to fail",
		"POST /v1/chat/completions 503": "only before the service has loaded its keys, at startup",
	}
	// Every admin route answers 429 once a client IP has sent five bad tokens
	// in a minute; triggering it would lock the test runner out of the admin
	// API, so TestAdminAuth_LocksOutAfterFiveFailures covers it.
	for _, response := range documentedResponses(t) {
		if strings.Contains(response, " /admin/") && strings.HasSuffix(response, " 429") {
			notInAcceptance[response] = "locks the test runner's IP out of the admin API for a minute"
		}
	}
	expected := expectedResponses(t, filepath.Join("..", "..", "..", "tests", "acceptance"))

	var documented, missing []string
	for _, response := range documentedResponses(t) {
		if _, skipped := notInAcceptance[response]; skipped {
			continue
		}
		documented = append(documented, response)
		if !expected[response] {
			missing = append(missing, response)
		}
	}
	for response := range notInAcceptance {
		assert.Contains(t, documentedResponses(t), response, "notInAcceptance names a response the docs do not")
	}
	t.Logf("acceptance tests cover %d of %d documented responses (%d excluded: notInAcceptance)",
		len(documented)-len(missing), len(documented), len(notInAcceptance))
	assert.Empty(t, missing, "documented responses no acceptance test expects")
}

// documentedResponses returns "METHOD /path status" for every response in the
// generated API docs, sorted.
func documentedResponses(t *testing.T) []string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "..", "..", "api", "openapi", "switchyard.yaml"))
	require.NoError(t, err)
	var spec struct {
		Paths map[string]map[string]struct {
			Responses map[string]any `yaml:"responses"`
		} `yaml:"paths"`
	}
	require.NoError(t, yaml.Unmarshal(data, &spec))

	var responses []string
	for path, operations := range spec.Paths {
		for method, operation := range operations {
			for status := range operation.Responses {
				responses = append(responses, strings.ToUpper(method)+" "+path+" "+status)
			}
		}
	}
	slices.Sort(responses)
	return responses
}

// pathParam is a Tavern variable used as a path segment.
var pathParam = regexp.MustCompile(`/\{[a-z_]+\}`)

// expectedResponses returns each "METHOD /path status" the acceptance tests in
// dir expect. Each test file holds its own requests and responses.
func expectedResponses(t *testing.T, dir string) map[string]bool {
	t.Helper()
	files, err := filepath.Glob(filepath.Join(dir, "test_*.tavern.yaml"))
	require.NoError(t, err)
	require.NotEmpty(t, files, "no acceptance tests found in %s", dir)

	expected := map[string]bool{}
	for _, file := range files {
		for _, doc := range readTavern(t, file) {
			for _, stage := range doc.Stages {
				// A saved value such as {team_id} stands for the spec's {id}.
				path := pathParam.ReplaceAllString(strings.TrimPrefix(stage.Request.URL, "{base_url}"), "/{id}")
				status := strconv.Itoa(stage.Response.StatusCode)
				expected[strings.ToUpper(stage.Request.Method)+" "+path+" "+status] = true
			}
		}
	}
	return expected
}

// readTavern decodes every YAML document in a Tavern file. Tavern's custom
// tags (!include, !int, !anystr...) sit on fields this test does not read.
func readTavern(t *testing.T, file string) []tavernDoc {
	t.Helper()
	data, err := os.ReadFile(filepath.Clean(file))
	require.NoError(t, err)

	var docs []tavernDoc
	decoder := yaml.NewDecoder(bytes.NewReader(data))
	for {
		var doc tavernDoc
		err := decoder.Decode(&doc)
		if errors.Is(err, io.EOF) {
			return docs
		}
		require.NoError(t, err, file)
		docs = append(docs, doc)
	}
}
