package rest

import (
	"encoding/json"
	"errors"
	"fmt"

	"github.com/hammadallauddin/switchyard/internal/domain/chat"
)

// OpenAI object names.
const (
	objectCompletion = "chat.completion"
	objectChunk      = "chat.completion.chunk"
)

var (
	// errUnsupported marks request fields the gateway does not accept.
	errUnsupported = errors.New("not supported")
	errStopType    = errors.New("stop must be a string or a list of strings")
)

// completionRequest is the OpenAI chat completions request. Fields the
// gateway does not use are ignored, except the ones it must refuse.
type completionRequest struct {
	Model               string          `json:"model"` // ignored: every request uses the configured chain
	Messages            []wireMessage   `json:"messages"`
	MaxTokens           int             `json:"max_tokens"`
	MaxCompletionTokens int             `json:"max_completion_tokens"`
	Temperature         *float64        `json:"temperature"`
	TopP                *float64        `json:"top_p"`
	Stop                stopList        `json:"stop"`
	ReasoningEffort     string          `json:"reasoning_effort"`
	Stream              bool            `json:"stream"`
	N                   int             `json:"n"`
	Tools               json.RawMessage `json:"tools"`
	Functions           json.RawMessage `json:"functions"`
}

type wireMessage struct {
	Role    string          `json:"role"`
	Content json.RawMessage `json:"content"`
}

// stopList accepts OpenAI's "stop" as one string or a list.
type stopList []string

type completionResponse struct {
	ID      string       `json:"id"`
	Object  string       `json:"object"`
	Created int64        `json:"created"`
	Model   string       `json:"model"`
	Choices []wireChoice `json:"choices"`
	Usage   wireUsage    `json:"usage"`
}

type wireChoice struct {
	Index        int         `json:"index"`
	Message      *wireAnswer `json:"message,omitempty"`
	Delta        *wireAnswer `json:"delta,omitempty"`
	FinishReason *string     `json:"finish_reason"`
}

type wireAnswer struct {
	Role    string `json:"role,omitempty"`
	Content string `json:"content"`
}

type wireUsage struct {
	PromptTokens     int `json:"prompt_tokens"`
	CompletionTokens int `json:"completion_tokens"`
	TotalTokens      int `json:"total_tokens"`
}

type chunkResponse struct {
	ID      string       `json:"id"`
	Object  string       `json:"object"`
	Created int64        `json:"created"`
	Model   string       `json:"model"`
	Choices []wireChoice `json:"choices"`
	Usage   *wireUsage   `json:"usage,omitempty"`
}

// UnmarshalJSON reads a string or a list of strings.
func (s *stopList) UnmarshalJSON(data []byte) error {
	var one string
	if err := json.Unmarshal(data, &one); err == nil {
		*s = stopList{one}
		return nil
	}
	var many []string
	if err := json.Unmarshal(data, &many); err != nil {
		return errStopType
	}
	*s = many
	return nil
}

// toChat maps the request to the domain, refusing what the gateway cannot
// honour. The error names the offending field.
func (c completionRequest) toChat() (chat.Request, error) {
	switch {
	case c.N > 1:
		return chat.Request{}, fmt.Errorf("n: more than one choice is %w", errUnsupported)
	case present(c.Tools):
		return chat.Request{}, fmt.Errorf("tools: %w", errUnsupported)
	case present(c.Functions):
		return chat.Request{}, fmt.Errorf("functions: %w", errUnsupported)
	}
	messages := make([]chat.Message, len(c.Messages))
	for i, message := range c.Messages {
		var content string
		if err := json.Unmarshal(message.Content, &content); err != nil {
			return chat.Request{}, fmt.Errorf("messages[%d].content: only text content is %w", i, errUnsupported)
		}
		messages[i] = chat.Message{Role: chat.Role(message.Role), Content: content}
	}
	maxTokens := c.MaxCompletionTokens
	if maxTokens == 0 {
		maxTokens = c.MaxTokens
	}
	return chat.Request{
		Model:       c.Model,
		Messages:    messages,
		MaxTokens:   maxTokens,
		Temperature: c.Temperature,
		TopP:        c.TopP,
		Stop:        c.Stop,
		Reasoning:   chat.Reasoning(c.ReasoningEffort),
	}, nil
}

func present(raw json.RawMessage) bool {
	return len(raw) > 0 && string(raw) != "null"
}

func toWireUsage(usage chat.Usage) wireUsage {
	return wireUsage{
		PromptTokens:     usage.PromptTokens,
		CompletionTokens: usage.CompletionTokens,
		TotalTokens:      usage.Total(),
	}
}

func finishReason(reason chat.FinishReason) *string {
	if reason == "" {
		return nil
	}
	return new(string(reason))
}
