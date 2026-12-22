//go:build e2e

package main_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	main "github.com/hammadallauddin/switchyard/cmd/service"
)

func TestE2E_ShippedConfigsAreValid(t *testing.T) {
	t.Parallel()
	for _, profile := range []string{"local"} {
		t.Run(profile, func(t *testing.T) {
			t.Parallel()
			content, err := os.ReadFile(shipped(profile))
			require.NoError(t, err)
			port := freePort(t)
			portLine := regexp.MustCompile(`(?m)^(\s*port:).*$`)
			config := portLine.ReplaceAllString(string(content), "${1} "+port) // only the port changes
			startService(t, port, writeConfig(t, config), fakeKeys, io.Discard)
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
		"no port":         {args: configFile("server:\n  drain_timeout: 1s\n"), wantErr: "server.port"},
		"port too high":   {args: configFile("server:\n  port: 70000\n"), wantErr: "server.port"},
		"no name":         {args: configFile("server:\n  port: 8080\n"), wantErr: "service.name"},
		"no model chain":  {args: configFile("service:\n  name: x\nserver:\n  port: 8080\n"), wantErr: "model: "},
		"bad level":       {args: configFile(valid + "log:\n  level: loud\n"), wantErr: "log.level"},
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
		"missing key":     {args: configFile(valid), getenv: noEnv, wantErr: "GEMINI_PRIMARY_KEY"},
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
			err := main.Run(t.Context(), io.Discard, tc.args, getenv)
			require.ErrorContains(t, err, tc.wantErr)
		})
	}
}
