package mockllm

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
)

// openAIRequest is the part of a chat completions body the mock reads.
type openAIRequest struct {
	Model    string          `json:"model"`
	Messages []openAIMessage `json:"messages"`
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
	sequence, proceed := s.admit(w, r, body.Model, writeOpenAIError)
	if !proceed {
		return
	}
	stop := "stop"
	writeJSON(w, http.StatusOK, openAIResponse{
		ID:     fmt.Sprintf("chatcmpl-mock-%d", sequence),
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
