package mockllm

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/hammadallauddin/switchyard/internal/app/provider"
	"github.com/hammadallauddin/switchyard/internal/domain/chat"
)

// streamer is what the gateway will use to stream from a provider.
type streamer interface {
	Stream(ctx context.Context, request chat.Request) (<-chan chat.Chunk, error)
}

// readStream joins the deltas and returns the last chunk.
func readStream(t *testing.T, chunks <-chan chat.Chunk) (string, chat.Chunk) {
	t.Helper()
	var text strings.Builder
	var last chat.Chunk
	timeout := time.After(2 * time.Second)
	for {
		select {
		case chunk, open := <-chunks:
			if !open {
				return text.String(), last
			}
			text.WriteString(chunk.Delta)
			last = chunk
		case <-timeout:
			t.Fatal("the stream did not close")
		}
	}
}

// adapters returns a Gemini and an OpenAI-compatible client for the mock.
func adapters(t *testing.T, baseURL string) map[string]streamer {
	t.Helper()
	return map[string]streamer{"gemini": geminiClient(t, baseURL), "openai_compatible": openAIClient(t, baseURL)}
}

func TestAdapters_StreamFromTheMock(t *testing.T) {
	t.Parallel()
	for name, client := range adapters(t, startMock(t)) {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			chunks, err := client.Stream(t.Context(), ask("model-"+name))
			require.NoError(t, err)

			text, last := readStream(t, chunks)

			assert.Equal(t, testReply, text)
			require.NoError(t, last.Err)
			assert.Equal(t, chat.FinishStop, last.FinishReason)
			require.NotNil(t, last.Usage)
			assert.Equal(t, 3, last.Usage.PromptTokens, "12 chars of prompt, counted as chars / 4")
		})
	}
}

func TestAdapters_CutStreamIsRetryable(t *testing.T) {
	t.Parallel()
	baseURL := startMock(t)
	addFault(t, baseURL, Fault{CutAfterChunks: 1})
	for name, client := range adapters(t, baseURL) {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			chunks, err := client.Stream(t.Context(), ask("model-"+name))
			require.NoError(t, err)

			_, last := readStream(t, chunks)

			providerErr, ok := errors.AsType[*provider.Error](last.Err)
			require.True(t, ok, "the cut arrives as an error chunk: %v", last.Err)
			assert.True(t, providerErr.Retryable, "so the router may fail over")
		})
	}
}
