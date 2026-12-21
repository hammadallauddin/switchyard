package provider

import (
	"context"
	"errors"
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/hammadallauddin/switchyard/internal/domain/chat"
)

const fakeType = "fake"

// fakeProvider records the config and client it was built with.
type fakeProvider struct {
	config Config
	client *http.Client
}

func (f *fakeProvider) Name() string { return f.config.Name }

func (f *fakeProvider) Chat(context.Context, chat.Request) (chat.Response, error) {
	return chat.Response{}, nil
}

func (f *fakeProvider) Stream(context.Context, chat.Request) (<-chan chat.Chunk, error) {
	return nil, nil //nolint:nilnil // the factory tests never stream
}

func newFake(config Config, client *http.Client) (Provider, error) {
	return &fakeProvider{config: config, client: client}, nil
}

func TestFactory_BuildsRegisteredType(t *testing.T) {
	t.Parallel()
	factory := NewFactory()
	factory.Register(fakeType, newFake)
	client := &http.Client{}

	built, err := factory.Build(Config{Name: "fake-primary", Type: fakeType, APIKey: "k"}, client)

	require.NoError(t, err)
	assert.Equal(t, "fake-primary", built.Name())
	fake, ok := built.(*fakeProvider)
	require.True(t, ok)
	assert.Same(t, client, fake.client, "every provider shares the client it is given")
	assert.Equal(t, "k", fake.config.APIKey.Reveal())
}

func TestFactory_UnknownType(t *testing.T) {
	t.Parallel()
	factory := NewFactory()
	factory.Register(fakeType, newFake)

	_, err := factory.Build(Config{Name: "mystery", Type: "carrier-pigeon"}, &http.Client{})

	require.ErrorIs(t, err, ErrUnknownType)
	require.ErrorContains(t, err, "mystery")
	require.ErrorContains(t, err, "carrier-pigeon")
}

func TestFactory_WrapsConstructorError(t *testing.T) {
	t.Parallel()
	errNoKey := errors.New("api key is required")
	factory := NewFactory()
	factory.Register(fakeType, func(Config, *http.Client) (Provider, error) { return nil, errNoKey })

	_, err := factory.Build(Config{Name: "fake-primary", Type: fakeType}, &http.Client{})

	require.ErrorIs(t, err, errNoKey)
	require.ErrorContains(t, err, "fake-primary")
}

func TestFactory_DuplicateRegisterPanics(t *testing.T) {
	t.Parallel()
	factory := NewFactory()
	factory.Register(fakeType, newFake)

	assert.PanicsWithValue(t, `provider type "fake" registered twice`, func() {
		factory.Register(fakeType, newFake)
	})
}
