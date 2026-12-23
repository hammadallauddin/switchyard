//go:build e2e

// Package main_test is the service's end-to-end spec. It runs the real Run,
// wired the way production wires it, against fakes of the outside systems:
// config loading, the gateway over real provider adapters talking to a fake
// LLM provider, the control plane over a real PostgreSQL and Kafka (in
// containers), health checks and a clean stop.
//
// TestMain mirrors main.go step by step: it starts the resources the
// service needs, builds the config that points at them, starts the service
// and waits until it is healthy, runs the scenarios, then shuts the service
// down gracefully and closes the resources. Scenarios that need a different
// config start their own instance with startService.
//
// Files follow the service's design. main_test.go mirrors main.go: the
// harness, its helpers, and the startup scenarios (config, logs, a clean
// stop). Every other file covers one domain or use case end to end, named
// after it: chat_test.go (the chat domain), policy_test.go (the model
// chain), tenancy_test.go (teams and keys). A scenario asserts everything
// its use case changes: the API answer, the database rows and the events
// published to Kafka.
package main_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	tcpostgres "github.com/testcontainers/testcontainers-go/modules/postgres"

	main "github.com/hammadallauddin/switchyard/cmd/service"
	"github.com/hammadallauddin/switchyard/internal/mock/llm"
	"github.com/hammadallauddin/switchyard/internal/testutil"
)

const (
	// waitFor bounds each eventual check and shutdown.
	waitFor = 5 * time.Second
	// startupWait bounds a service's startup: longer than waitFor, since
	// scenarios start containers and replicas in parallel and share the CPU.
	startupWait = 15 * time.Second
	// requestTimeout bounds one HTTP call from a test, a slow stream included.
	requestTimeout = 30 * time.Second
	// tick is how often an eventual check polls.
	tick = 20 * time.Millisecond
	// testProfilePort must match server.port in configuration-test.yaml.
	testProfilePort = "18080"
	// testProfileLLMAddr must match the providers' base_url in
	// configuration-test.yaml.
	testProfileLLMAddr = "127.0.0.1:18090"
	// testProfileKafkaPort must match kafka.brokers in configuration-test.yaml.
	testProfileKafkaPort = 19092
	// testProfileValkeyPort must match valkey.addr in configuration-test.yaml.
	testProfileValkeyPort = 16379
	// testValkeyPassword is the Valkey password the service under test gets.
	testValkeyPassword = "e2e-valkey-password" //nolint:gosec // a made-up password for the test container
	// postgresImage must match deploy/compose.yaml.
	postgresImage = "postgres:18-alpine"
	// testAdminToken is the admin token the service under test gets.
	testAdminToken = "e2e-admin-token-0123456789abcdefghij" //nolint:gosec // a made-up token for the test service
	// containerTimeout bounds starting and stopping the containers.
	containerTimeout = 3 * time.Minute
)

var (
	errRunStopped       = errors.New("the service stopped before it was healthy")
	errUnexpectedStatus = errors.New("unexpected status")
)

// Set once by TestMain, then only read.
var (
	// serviceURL is the base URL of the service TestMain starts. Scenarios
	// that need no special config call it.
	serviceURL string //nolint:gochecknoglobals // see above
	// databaseURL and kafkaBroker reach the containers, so scenarios can
	// check what the service wrote and published.
	databaseURL string //nolint:gochecknoglobals // see above
	kafkaBroker string //nolint:gochecknoglobals // see above
	valkeyAddr  string //nolint:gochecknoglobals // see above
	// teamKey is an active team API key on that service, for scenarios that
	// call the gateway as a team.
	teamKey string //nolint:gochecknoglobals // see above
	// testProfile is the shipped test config, for replicaConfig.
	testProfile string //nolint:gochecknoglobals // see above
)

func TestMain(m *testing.M) {
	os.Exit(runE2E(m))
}

// runE2E does what main.Run does in production, for the e2e tests, and
// returns the exit code.
func runE2E(m *testing.M) int {
	// 1. Resources: the fake LLM provider the gateway calls, and PostgreSQL
	// and Kafka for the control plane.
	llm, err := startFakeLLM(testProfileLLMAddr)
	if err != nil {
		fmt.Fprintln(os.Stderr, "e2e: start the fake LLM provider:", err)
		return 1
	}
	defer llm.Close()
	stopContainers, err := startContainers()
	if err != nil {
		fmt.Fprintln(os.Stderr, "e2e:", err)
		return 1
	}
	defer stopContainers()

	// 2. Config: the shipped test profile, which points at those resources;
	// secrets (the DSN, the admin token, fake provider keys) come from testEnv.
	args := []string{"-config", shipped("test")}
	content, err := os.ReadFile(shipped("test"))
	if err != nil {
		fmt.Fprintln(os.Stderr, "e2e: read the test profile:", err)
		return 1
	}
	testProfile = string(content)

	// 3. Start the service and wait until it is healthy.
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- main.Run(ctx, io.Discard, args, testEnv) }()
	serviceURL = "http://127.0.0.1:" + testProfilePort
	if err := waitHealthy(serviceURL, done); err != nil {
		fmt.Fprintln(os.Stderr, "e2e: start the service:", err)
		return 1
	}
	if teamKey, err = issueTeamKey(serviceURL); err != nil {
		fmt.Fprintln(os.Stderr, "e2e: issue a team key:", err)
		return 1
	}

	// 4. Run the scenarios.
	code := m.Run()

	// 5. Graceful shutdown: Run must return nil soon after its context ends.
	cancel()
	select {
	case err := <-done:
		if err != nil {
			fmt.Fprintln(os.Stderr, "e2e: the service did not stop cleanly:", err)
			code = 1
		}
	case <-time.After(waitFor):
		fmt.Fprintln(os.Stderr, "e2e: the service did not stop within", waitFor)
		code = 1
	}
	return code
}

// startContainers starts PostgreSQL and Kafka and returns a function that
// removes them.
func startContainers() (func(), error) {
	ctx, cancel := context.WithTimeout(context.Background(), containerTimeout)
	defer cancel()
	db, err := tcpostgres.Run(ctx, postgresImage, tcpostgres.WithDatabase("switchyard"), tcpostgres.BasicWaitStrategies())
	if err != nil {
		return nil, fmt.Errorf("start postgres: %w", err)
	}
	stop := func() {
		stopCtx, stopCancel := context.WithTimeout(context.Background(), containerTimeout)
		defer stopCancel()
		_ = db.Terminate(stopCtx)
	}
	if databaseURL, err = db.ConnectionString(ctx, "sslmode=disable"); err != nil {
		stop()
		return nil, fmt.Errorf("postgres dsn: %w", err)
	}
	kafka, err := testutil.StartKafka(ctx, testProfileKafkaPort)
	if err != nil {
		stop()
		return nil, err
	}
	kafkaBroker = kafka.Broker
	valkey, err := testutil.StartValkey(ctx, testProfileValkeyPort, testValkeyPassword)
	if err != nil {
		stopCtx, stopCancel := context.WithTimeout(context.Background(), containerTimeout)
		defer stopCancel()
		_ = kafka.Stop(stopCtx)
		stop()
		return nil, err
	}
	valkeyAddr = valkey.Addr
	return func() {
		stopCtx, stopCancel := context.WithTimeout(context.Background(), containerTimeout)
		defer stopCancel()
		_ = valkey.Stop(stopCtx)
		_ = kafka.Stop(stopCtx)
		stop()
	}, nil
}

// testEnv is the environment the service under test reads secrets from.
func testEnv(name string) string {
	switch name {
	case "DATABASE_URL":
		return databaseURL
	case "SWITCHYARD_ADMIN_TOKEN":
		return testAdminToken
	case "VALKEY_PASSWORD":
		return testValkeyPassword
	default:
		return fakeKeys(name)
	}
}

// issueTeamKey creates a team and a key through the admin API, and waits
// until the gateway accepts the key (it learns of new keys through Kafka).
func issueTeamKey(baseURL string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), waitFor)
	defer cancel()
	var team, key struct{ ID, Key string }
	if err := adminPost(ctx, baseURL+"/admin/v1/teams",
		`{"slug":"e2e-callers","name":"E2E callers","rps":1000,"burst":2000}`, &team); err != nil {
		return "", err
	}
	if err := adminPost(ctx, baseURL+"/admin/v1/teams/"+team.ID+"/keys", `{"name":"e2e"}`, &key); err != nil {
		return "", err
	}
	ticker := time.NewTicker(tick)
	defer ticker.Stop()
	for {
		// An empty body is refused with 400 once the key is accepted, 401 before.
		if status, err := post(ctx, baseURL+"/v1/chat/completions", "{}", "Bearer "+key.Key); err == nil &&
			status == http.StatusBadRequest {
			return key.Key, nil
		}
		select {
		case <-ctx.Done():
			return "", fmt.Errorf("the gateway did not accept the new key: %w", ctx.Err())
		case <-ticker.C:
		}
	}
}

// adminPost sends body to the admin API and decodes the 201 answer into out.
func adminPost(ctx context.Context, url, body string, out any) error {
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, url, strings.NewReader(body))
	if err != nil {
		return err
	}
	request.Header.Set("Authorization", "Bearer "+testAdminToken)
	response, err := testClient.Do(request)
	if err != nil {
		return err
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode != http.StatusCreated {
		return fmt.Errorf("POST %s: %w %d", url, errUnexpectedStatus, response.StatusCode)
	}
	return json.NewDecoder(response.Body).Decode(out)
}

// post sends body with the given Authorization and returns the status.
func post(ctx context.Context, url, body, authorization string) (int, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, url, strings.NewReader(body))
	if err != nil {
		return 0, err
	}
	request.Header.Set("Authorization", authorization)
	response, err := testClient.Do(request)
	if err != nil {
		return 0, err
	}
	_ = response.Body.Close()
	return response.StatusCode, nil
}

// waitHealthy polls baseURL/health until it answers 200, Run returns
// (on done), or startupWait passes.
func waitHealthy(baseURL string, done <-chan error) error {
	deadline := time.NewTimer(startupWait)
	defer deadline.Stop()
	ticker := time.NewTicker(tick)
	defer ticker.Stop()
	for !healthy(baseURL) {
		select {
		case err := <-done:
			return fmt.Errorf("%w: %w", errRunStopped, err)
		case <-deadline.C:
			return fmt.Errorf("no healthy answer from %s within %s", baseURL, startupWait)
		case <-ticker.C:
		}
	}
	return nil
}

// healthy reports whether baseURL/health answers 200.
func healthy(baseURL string) bool {
	request, err := http.NewRequestWithContext(context.Background(), http.MethodGet, baseURL+"/health", nil)
	if err != nil {
		return false
	}
	response, err := testClient.Do(request)
	if err != nil {
		return false
	}
	_ = response.Body.Close()
	return response.StatusCode == http.StatusOK
}

// startService runs another instance of the service, with the config at
// path, until the test ends, when it requires a clean shutdown. It returns
// the base URL.
func startService(t *testing.T, port, path string, getenv func(string) string, logs io.Writer) string {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- main.Run(ctx, logs, []string{"-config", path}, getenv) }()
	baseURL := "http://127.0.0.1:" + port
	require.NoError(t, waitHealthy(baseURL, done))
	t.Cleanup(func() {
		cancel()
		select {
		case err := <-done:
			assert.NoError(t, err, "Run returns nil after a clean shutdown")
		case <-time.After(waitFor):
			t.Error("Run did not stop after cancel")
		}
	})
	return baseURL
}

// shipped is the path of a profile's config file in the repository.
func shipped(profile string) string {
	return filepath.Join("..", "..", "resources", "config", "configuration-"+profile+".yaml")
}

// writeConfig writes a config file and returns its path.
func writeConfig(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "configuration-test.yaml")
	require.NoError(t, os.WriteFile(path, []byte(content), 0o600)) //nolint:gosec // path is under t.TempDir()
	return path
}

// freePort returns a port nothing listens on.
func freePort(t *testing.T) string {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	_, port, err := net.SplitHostPort(listener.Addr().String())
	require.NoError(t, err)
	require.NoError(t, listener.Close())
	return port
}

// replicaConfig is the shipped test profile for another replica of the
// service on port, calling the fake provider at llmURL (both chain entries)
// and Valkey at valkey (the shared container when empty). It joins the same
// database, Kafka and Valkey as the service TestMain started, like a second
// replica behind the edge.
func replicaConfig(t *testing.T, port, llmURL, valkey string) string {
	t.Helper()
	config := strings.ReplaceAll(testProfile, "port: "+testProfilePort, "port: "+port)
	config = strings.ReplaceAll(config, "http://"+testProfileLLMAddr, llmURL)
	if valkey != "" {
		config = strings.ReplaceAll(config, "addr: localhost:"+strconv.Itoa(testProfileValkeyPort), "addr: "+valkey)
	}
	return writeConfig(t, config)
}

// controlPlaneBlock is the config that turns the control plane on, with the
// e2e database (DATABASE_URL in testEnv) and the given Kafka broker.
func controlPlaneBlock(broker string) string {
	return "controlplane:\n  enabled: true\n  admin_token_env: SWITCHYARD_ADMIN_TOKEN\n" +
		"database:\n  dsn_env: DATABASE_URL\n  migrate: true\n" +
		"kafka:\n  brokers: [" + broker + "]\n" +
		"valkey:\n  addr: " + valkeyAddr + "\n  username: switchyard\n  password_env: VALKEY_PASSWORD\n"
}

// fakeKeys supplies a made-up value for every API key variable.
func fakeKeys(name string) string {
	for _, suffix := range []string{"_KEY", "_KEY_PRIMARY", "_KEY_SECONDARY"} {
		if strings.HasSuffix(name, suffix) {
			return "fake-key-for-" + name
		}
	}
	return ""
}

func noEnv(string) string { return "" }

// startFakeLLM serves the fake LLM provider (internal/mock/llm) on addr.
// The caller closes it.
func startFakeLLM(addr string) (*httptest.Server, error) {
	listener, err := net.Listen("tcp", addr)
	if err != nil {
		return nil, err
	}
	server := httptest.NewUnstartedServer(llm.NewServer(llm.Config{}).Handler())
	_ = server.Listener.Close()
	server.Listener = listener
	server.Start()
	return server, nil
}

// startMock serves a fake LLM provider of the test's own, on a free port,
// until the test ends, and returns its base URL. Use it to inject faults
// without touching the provider TestMain started.
func startMock(t *testing.T) string {
	t.Helper()
	server, err := startFakeLLM("127.0.0.1:0")
	require.NoError(t, err)
	t.Cleanup(server.Close)
	return server.URL
}

// addFault tells the fake provider at mockURL to fail.
func addFault(t *testing.T, mockURL, fault string) {
	t.Helper()
	response := do(t, http.MethodPost, mockURL+"/_mock/faults", fault)
	require.Less(t, response.code, 300, response.body)
}

// reply is an HTTP response, read in full.
type reply struct {
	code   int
	header http.Header
	body   string
}

// do sends a request and reads the whole response. A connection error
// returns the zero reply, so eventual checks can poll with it.
func do(t *testing.T, method, url, body string) reply {
	t.Helper()
	return doAs(t, "", method, url, body)
}

// callGateway calls the gateway of the service TestMain started as the
// team holding teamKey.
func callGateway(t *testing.T, body string) reply {
	t.Helper()
	return doAs(t, teamKey, http.MethodPost, serviceURL+"/v1/chat/completions", body)
}

// testClient is the e2e tests' HTTP client: a stuck call fails its test
// within requestTimeout instead of holding the suite until its deadline.
var testClient = &http.Client{Timeout: requestTimeout} //nolint:gochecknoglobals // shared, safe for concurrent use

// doAs sends a request with key as the bearer token (none if empty).
func doAs(t *testing.T, key, method, url, body string) reply {
	t.Helper()
	request, err := http.NewRequestWithContext(t.Context(), method, url, strings.NewReader(body))
	require.NoError(t, err)
	if key != "" {
		request.Header.Set("Authorization", "Bearer "+key)
	}
	response, err := testClient.Do(request)
	if err != nil {
		t.Logf("%s %s: %v", method, url, err)
		return reply{}
	}
	defer func() { _ = response.Body.Close() }()
	data, err := io.ReadAll(response.Body)
	require.NoError(t, err)
	return reply{code: response.StatusCode, header: response.Header, body: string(data)}
}

// gatewayConfig is a complete config: a model chain over the given
// providers (name, mock URL), in order. The server block is last, so tests
// can add keys to it.
func gatewayConfig(port string, providers ...[2]string) string {
	var config strings.Builder
	config.WriteString("service:\n  name: switchyard-e2e\nrouting:\n  backoff_base: 1ms\n  backoff_max: 1ms\nproviders:\n")
	for _, p := range providers {
		config.WriteString("  - {name: " + p[0] + ", type: gemini, base_url: " + p[1] +
			", api_key_env: " + strings.ToUpper(strings.ReplaceAll(p[0], "-", "_")) + "_KEY}\n")
	}
	config.WriteString("model:\n  attempt_timeout: 5s\n  chain:\n")
	for _, p := range providers {
		config.WriteString("    - {provider: " + p[0] + ", model: gemini-3.6-flash}\n")
	}
	config.WriteString("server:\n  port: " + port + "\n  drain_timeout: 1s\n")
	return config.String()
}

// events splits an SSE body into its data payloads.
func events(body string) []string {
	var data []string
	scanner := bufio.NewScanner(strings.NewReader(body))
	for scanner.Scan() {
		if payload, ok := strings.CutPrefix(scanner.Text(), "data: "); ok {
			data = append(data, payload)
		}
	}
	return data
}

func TestE2E_ShippedConfigsAreValid(t *testing.T) {
	t.Parallel()
	for _, profile := range []string{"local", "local-llm"} {
		t.Run(profile, func(t *testing.T) {
			t.Parallel()
			content, err := os.ReadFile(shipped(profile))
			require.NoError(t, err)
			port := freePort(t)
			// Only the addresses change: the port (pprof off), the e2e Kafka
			// broker and Valkey (the database comes from DATABASE_URL in testEnv).
			portLine := regexp.MustCompile(`(?m)^(\s*port:).*$`)
			config := portLine.ReplaceAllString(string(content), "${1} "+port)
			debugLine := regexp.MustCompile(`(?m)^(\s*debug_port:).*$`) // profiles share 6060: off here
			config = debugLine.ReplaceAllString(config, "${1} 0")
			brokersLine := regexp.MustCompile(`(?m)^(\s*brokers:).*$`)
			config = brokersLine.ReplaceAllString(config, "${1} ["+kafkaBroker+"]")
			addrLine := regexp.MustCompile(`(?m)^(\s*addr:).*$`) // valkey.addr
			config = addrLine.ReplaceAllString(config, "${1} "+valkeyAddr)
			startService(t, port, writeConfig(t, config), testEnv, io.Discard)
		})
	}
}

func TestE2E_LogsWithTheConfiguredName(t *testing.T) {
	t.Parallel()
	port := freePort(t)
	var logs bytes.Buffer
	config := gatewayConfig(port, [2]string{"gemini-primary", "http://127.0.0.1:1"})
	args := []string{"-config", writeConfig(t, config)}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- main.Run(ctx, &logs, args, fakeKeys) }()
	healthy := func() bool {
		return do(t, http.MethodGet, "http://127.0.0.1:"+port+"/health", "").code == http.StatusOK
	}
	require.Eventually(t, healthy, waitFor, tick)
	cancel()
	require.NoError(t, <-done)

	first, _, _ := bytes.Cut(logs.Bytes(), []byte("\n")) // read only after Run returned
	var line map[string]any
	require.NoError(t, json.Unmarshal(first, &line))
	assert.Equal(t, "switchyard-e2e", line["service"])
	assert.Equal(t, "listening", line["msg"])
	assert.Equal(t, []any{"gemini-primary/gemini-3.6-flash"}, line["model_chain"])
	assert.NotContains(t, logs.String(), "fake-key", "keys are never logged")
}

func TestE2E_RejectsBadConfig(t *testing.T) {
	t.Parallel()
	valid := gatewayConfig("8080", [2]string{"gemini-primary", "http://127.0.0.1:1"})
	configFile := func(content string) []string { return []string{"-config", writeConfig(t, content)} }
	tests := map[string]struct {
		args    []string
		getenv  func(string) string
		wantErr string
	}{
		"missing file":    {args: []string{"-config", filepath.Join(t.TempDir(), "absent.yaml")}, wantErr: "read config"},
		"unknown key":     {args: configFile(valid + "  listen: :80\n"), wantErr: "listen"},
		"bad drain":       {args: configFile("server:\n  drain_timeout: -1s\n"), wantErr: "server.drain_timeout"},
		"bad header wait": {args: configFile("server:\n  read_header_timeout: -1s\n"), wantErr: "server.read_header_timeout"},
		"bad idle":        {args: configFile("server:\n  idle_timeout: -1s\n"), wantErr: "server.idle_timeout"},
		"bad delay":       {args: configFile("server:\n  shutdown_delay: -1s\n"), wantErr: "server.shutdown_delay"},
		"no port":         {args: configFile("server:\n  drain_timeout: 1s\n"), wantErr: "server.port"},
		"port too high":   {args: configFile("server:\n  port: 70000\n"), wantErr: "server.port"},
		"bad proxy CIDR":  {args: configFile("server:\n  trusted_proxies: [edge]\n"), wantErr: "server.trusted_proxies"},
		"no name":         {args: configFile("server:\n  port: 8080\n"), wantErr: "service.name"},
		"no model chain":  {args: configFile("service:\n  name: x\nserver:\n  port: 8080\n"), wantErr: "model: "},
		"bad level":       {args: configFile(valid + "log:\n  level: loud\n"), wantErr: "log.level"},
		"debug port is the API port": {
			args: configFile(valid + "  debug_port: 8080\n"), wantErr: "server.debug_port",
		},
		"bad traces URL": {
			args: configFile(valid + "telemetry:\n  traces_url: tempo:4318\n"), wantErr: "telemetry.traces_url",
		},
		"negative retries": {
			args: configFile(strings.Replace(valid, "routing:\n", "routing:\n  retries: -1\n", 1)), wantErr: "routing.retries",
		},
		"unknown provider in route": {
			args:    configFile(strings.Replace(valid, "provider: gemini-primary", "provider: ghost", 1)),
			wantErr: "model.chain[0]: provider ghost is not in providers",
		},
		"duplicate provider": {
			args:    configFile(strings.Replace(valid, "model:", "  - {name: gemini-primary, type: gemini}\nmodel:", 1)),
			wantErr: "gemini-primary is defined twice",
		},
		"invalid chain": {
			args:    configFile(strings.Replace(valid, "attempt_timeout: 5s", "attempt_timeout: 0s", 1)),
			wantErr: "attempt_timeout",
		},
		"unknown provider type": {
			args: configFile(strings.Replace(valid, "type: gemini", "type: palm", 1)), wantErr: "unknown provider type",
		},
		"missing key": {args: configFile(valid), getenv: noEnv, wantErr: "GEMINI_PRIMARY_KEY"},
		"control plane without its settings": {
			args:    configFile(valid + "controlplane:\n  enabled: true\n"),
			wantErr: "controlplane.admin_token_env is required",
		},
		"negative retention": {
			args:    configFile(valid + "ledger:\n  retention:\n    keep: -1h\n"),
			wantErr: "ledger.retention.keep must not be negative",
		},
		"pool sizes": {
			args:    configFile(valid + "database:\n  max_conns: 1\n  min_conns: 2\n"),
			wantErr: "database.min_conns must not exceed database.max_conns",
		},
		"no database url": {
			args: configFile(valid + controlPlaneBlock(kafkaBroker)), getenv: fakeKeys, wantErr: "DATABASE_URL",
		},
		"weak admin token": {
			args: configFile(valid + controlPlaneBlock(kafkaBroker)), wantErr: "admin token must be at least 32",
			getenv: func(name string) string {
				if name == "SWITCHYARD_ADMIN_TOKEN" {
					return "short"
				}
				return testEnv(name)
			},
		},
		"unknown flag":    {args: []string{"-port", "80"}, wantErr: "parse flags"},
		"stray argument":  {args: append(configFile(valid), "extra"), wantErr: "unexpected arguments"},
		"profile default": {args: nil, wantErr: "resources/config/configuration-local.yaml"},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			getenv := tc.getenv
			if getenv == nil {
				getenv = fakeKeys
			}
			// A config that is valid by mistake would serve until stopped:
			// the timeout turns that into a failure, not a hang.
			ctx, cancel := context.WithTimeout(t.Context(), waitFor)
			defer cancel()
			err := main.Run(ctx, io.Discard, tc.args, getenv)
			require.ErrorContains(t, err, tc.wantErr)
		})
	}
}

// TestE2E_ShutdownTurnsReadinessOffBeforeStopping: after shutdown starts,
// the service keeps serving for server.shutdown_delay with /ready at 503, so
// load balancers stop sending traffic before connections are refused; then
// Run returns nil.
func TestE2E_ShutdownTurnsReadinessOffBeforeStopping(t *testing.T) {
	t.Parallel()
	port := freePort(t)
	config := gatewayConfig(port, [2]string{"gemini-primary", "http://127.0.0.1:1"}) + "  shutdown_delay: 1s\n"
	args := []string{"-config", writeConfig(t, config)}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- main.Run(ctx, io.Discard, args, testEnv) }()
	baseURL := "http://127.0.0.1:" + port
	require.NoError(t, waitHealthy(baseURL, done))
	require.Equal(t, http.StatusOK, do(t, http.MethodGet, baseURL+"/ready", "").code)

	cancel()
	require.Eventually(t, func() bool {
		return do(t, http.MethodGet, baseURL+"/ready", "").code == http.StatusServiceUnavailable
	}, waitFor, tick, "/ready turns 503 once shutdown starts")
	assert.Equal(t, http.StatusOK, do(t, http.MethodGet, baseURL+"/health", "").code, "still serving during the delay")

	select {
	case err := <-done:
		require.NoError(t, err)
	case <-time.After(waitFor):
		t.Fatal("Run did not stop after the shutdown delay")
	}
	assert.Equal(t, 0, do(t, http.MethodGet, baseURL+"/health", "").code, "connections are refused after shutdown")
}

// TestScenario_GracefulShutdownDropsNothing: a replica stopped while 20
// calls are in flight (5 of them streams) finishes every one: each gets its
// answer, each stream ends with [DONE], and each call reaches the ledger
// exactly once.
func TestScenario_GracefulShutdownDropsNothing(t *testing.T) {
	t.Parallel()
	const calls, streams = 20, 5
	slow := startMock(t)
	addFault(t, slow, `{"delay_ms":500}`) // every answer takes half a second
	port := freePort(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	args := []string{"-config", replicaConfig(t, port, slow, "")}
	go func() { done <- main.Run(ctx, io.Discard, args, testEnv) }()
	replica := "http://127.0.0.1:" + port
	require.NoError(t, waitHealthy(replica, done))
	_, key := newTeamKey(t, `"rps":1000,"burst":1000,"budget_micros":1000000`)
	require.Eventually(t, func() bool {
		return doAs(t, key, http.MethodPost, replica+"/v1/chat/completions", "{}").code == http.StatusBadRequest
	}, waitFor, tick, "the replica has the key")

	answers := make([]reply, calls)
	var wg sync.WaitGroup
	for i := range calls {
		body := chatRequest
		if i < streams {
			body = streamRequest
		}
		wg.Go(func() { answers[i] = doAs(t, key, http.MethodPost, replica+"/v1/chat/completions", body) })
	}
	require.Eventually(t, func() bool {
		return strings.Contains(do(t, http.MethodGet, slow+"/_mock/requests", "").body, `"count":20`)
	}, waitFor, tick, "every call is in flight")
	cancel() // stop the replica: SIGTERM in production
	wg.Wait()
	select {
	case err := <-done:
		require.NoError(t, err)
	case <-time.After(waitFor):
		t.Fatal("the replica did not stop")
	}

	ids := make([]string, 0, calls)
	for i, answer := range answers {
		require.Equal(t, http.StatusOK, answer.code, "call %d: %s", i, answer.body)
		if i < streams {
			data := events(answer.body)
			assert.Equal(t, "[DONE]", data[len(data)-1], "stream %d ends cleanly", i)
		}
		ids = append(ids, answer.header.Get("X-Request-ID"))
	}
	pool := openDatabase(t)
	require.Eventually(t, func() bool {
		var rows int
		err := pool.QueryRow(t.Context(), "SELECT count(*) FROM usage_events WHERE request_id = ANY($1)", ids).Scan(&rows)
		return err == nil && rows == calls
	}, ledgerWait, tick, "each call is in the ledger exactly once")
}
