package mockllm

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
)

// openAIRequest is the part of a chat completions body the mock reads.
type openAIRequest struct {
	Model         string          `json:"model"`
	Messages      []openAIMessage `json:"messages"`
	Stream        bool            `json:"stream"`
	StreamOptions struct {
		IncludeUsage bool `json:"include_usage"`
	} `json:"stream_options"`
}

type openAIMessage struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

type openAIResponse struct {
	ID      string         `json:"id"`
	Object  string         `json:"object"`
	Model   string         `json:"model"`
	Choices []openAIChoice `json:"choices"`
	Usage   *openAIUsage   `json:"usage,omitempty"`
}

type openAIChoice struct {
	Index        int            `json:"index"`
	Message      *openAIMessage `json:"message,omitempty"`
	FinishReason *string        `json:"finish_reason"`
}

// openAIChunk is one chat.completion.chunk stream event.
type openAIChunk struct {
	ID      string              `json:"id"`
	Object  string              `json:"object"`
	Model   string              `json:"model"`
	Choices []openAIChunkChoice `json:"choices"`
	Usage   *openAIUsage        `json:"usage,omitempty"`
}

type openAIChunkChoice struct {
	Index        int         `json:"index"`
	Delta        openAIDelta `json:"delta"`
	FinishReason *string     `json:"finish_reason"`
}

type openAIDelta struct {
	Role    string `json:"role,omitempty"`
	Content string `json:"content,omitempty"`
}

type openAIUsage struct {
	PromptTokens     int `json:"prompt_tokens"`
	CompletionTokens int `json:"completion_tokens"`
	TotalTokens      int `json:"total_tokens"`
}

// handleOpenAI serves POST /v1/chat/completions.
func (s *Server) handleOpenAI(w http.ResponseWriter, r *http.Request) {
	var body openAIRequest
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		http.Error(w, "invalid json: "+err.Error(), http.StatusBadRequest)
		return
	}
	admitted := s.admit(w, r, body.Model, writeOpenAIError)
	if !admitted.proceed {
		return
	}
	id := fmt.Sprintf("chatcmpl-mock-%d", admitted.sequence)
	if body.Stream {
		s.streamEvents(w, r, admitted.fault, s.openAIEvents(id, body), true)
		return
	}
	stop := "stop"
	writeJSON(w, http.StatusOK, openAIResponse{
		ID:     id,
		Object: "chat.completion",
		Model:  body.Model,
		Choices: []openAIChoice{{
			Message:      &openAIMessage{Role: "assistant", Content: s.config.Reply},
			FinishReason: &stop,
		}},
		Usage: s.openAIUsage(body),
	})
}

// openAIUsage bills the prompt text and the reply.
func (s *Server) openAIUsage(body openAIRequest) *openAIUsage {
	var prompt strings.Builder
	for _, message := range body.Messages {
		prompt.WriteString(message.Content)
	}
	usage := openAIUsage{PromptTokens: tokens(prompt.String()), CompletionTokens: tokens(s.config.Reply)}
	usage.TotalTokens = usage.PromptTokens + usage.CompletionTokens
	return &usage
}

// openAIEvents is the reply as stream events: one per word (the first also
// names the role), a finish event, and a usage event when asked for.
func (s *Server) openAIEvents(id string, body openAIRequest) []any {
	chunk := func(choices []openAIChunkChoice, usage *openAIUsage) openAIChunk {
		return openAIChunk{ID: id, Object: "chat.completion.chunk", Model: body.Model, Choices: choices, Usage: usage}
	}
	var events []any
	for index, word := range pieces(s.config.Reply) {
		delta := openAIDelta{Content: word}
		if index == 0 {
			delta.Role = "assistant"
		}
		events = append(events, chunk([]openAIChunkChoice{{Delta: delta}}, nil))
	}
	stop := "stop"
	events = append(events, chunk([]openAIChunkChoice{{FinishReason: &stop}}, nil))
	if body.StreamOptions.IncludeUsage {
		events = append(events, chunk([]openAIChunkChoice{}, s.openAIUsage(body)))
	}
	return events
}
