package testutil

import (
	"context"
	"fmt"
	"strconv"
	"time"

	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/wait"
)

const (
	// ValkeyImage is the store the tests run against; keep it in step with
	// deploy/compose.yaml. Ready in under a second with a 76 MB image
	// (redis:8-alpine: 183 MB; measured 2026-12-22).
	ValkeyImage = "valkey/valkey:9-alpine"
	// ValkeyUser is the ACL user the service logs in as; it may only touch
	// the keys the gateway owns, as in deploy/valkey/users.acl.
	ValkeyUser = "switchyard"
	// valkeyStartTimeout bounds how long Valkey may take to come up.
	valkeyStartTimeout = time.Minute
)

// Valkey is a running Valkey server.
type Valkey struct {
	// Addr is the address clients dial, such as "localhost:51234".
	Addr      string
	container testcontainers.Container
}

// StartValkey starts Valkey on localhost:port (0 picks a free one), with
// the default user off and ValkeyUser logging in with password.
func StartValkey(ctx context.Context, port int, password string) (*Valkey, error) {
	if port == 0 {
		var err error
		if port, err = freePort(ctx); err != nil {
			return nil, err
		}
	}
	portText := strconv.Itoa(port)
	container, err := testcontainers.GenericContainer(ctx, testcontainers.GenericContainerRequest{
		Image:              ValkeyImage,
		ExposedPorts:       []string{portText + "/tcp"},
		HostConfigModifier: bindSamePort(portText),
		Cmd: []string{
			"valkey-server", "--port", portText, "--save", "", "--appendonly", "no",
			"--user", "default", "off",
			"--user", ValkeyUser, "on", ">" + password, "~ratelimit:*", "~spend:*",
			"-@all", "+@read", "+@write", "+@scripting", "+@connection",
		},
		WaitingFor: wait.ForLog("Ready to accept connections").WithStartupTimeout(valkeyStartTimeout),
		Started:    true,
	})
	if err != nil {
		return nil, fmt.Errorf("start valkey: %w", err)
	}
	return &Valkey{Addr: "localhost:" + portText, container: container}, nil
}

// Stop removes the server.
func (v *Valkey) Stop(ctx context.Context) error {
	if err := v.container.Terminate(ctx); err != nil {
		return fmt.Errorf("stop valkey: %w", err)
	}
	return nil
}
