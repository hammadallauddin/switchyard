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
	// Ignored: every request uses the configured model chain.
	Model string `example:"any" json:"model"`
	// The conversation so far; at least one message.
	Messages []wireMessage `json:"messages" validate:"required"`
	// Deprecated by OpenAI in favour of max_completion_tokens; capped at the chain entry's limit.
	MaxTokens int `json:"max_tokens" minimum:"0"`
	// The most tokens to generate; capped at the chain entry's limit.
	MaxCompletionTokens int `json:"max_completion_tokens" minimum:"0"`
	// Sampling temperature.
	Temperature *float64 `json:"temperature" maximum:"2" minimum:"0"`
	// Nucleus sampling.
	TopP *float64 `json:"top_p" maximum:"1" minimum:"0"`
	// Up to 4 sequences that end the answer; a string or a list of strings.
	Stop stopList `json:"stop" swaggertype:"array,string"`
	// How hard the model thinks, where it can.
	ReasoningEffort string `enums:"minimal,low,medium,high" json:"reasoning_effort"`
	// Answer with server-sent events.
	Stream bool `json:"stream"`
	// Only 1 is supported.
	N int `json:"n" maximum:"1"`
	// Not supported: a request with tools gets a 400.
	Tools json.RawMessage `json:"tools" swaggertype:"array,object"`
	// Not supported: a request with functions gets a 400.
	Functions json.RawMessage `json:"functions" swaggertype:"array,object"`
} //	@name	ChatCompletionRequest

// wireMessage is one message of the conversation.
type wireMessage struct {
	Role string `enums:"system,user,assistant" example:"user" json:"role"`
	// Text only.
	Content json.RawMessage `example:"Hello!" json:"content" swaggertype:"string"`
} //	@name	ChatMessage

// stopList accepts OpenAI's "stop" as one string or a list.
type stopList []string

// completionResponse is a whole answer.
type completionResponse struct {
	ID     string `example:"chatcmpl-abc123" json:"id"`
	Object string `example:"chat.completion" json:"object"`
	// Unix seconds.
	Created int64 `json:"created"`
	// The model that answered.
	Model   string       `example:"gemini-3.5-flash-lite" json:"model"`
	Choices []wireChoice `json:"choices"`
	Usage   wireUsage    `json:"usage"`
} //	@name	ChatCompletion

// wireChoice is the one answer; message in a whole answer, delta in a chunk.
type wireChoice struct {
	Index        int         `json:"index"`
	Message      *wireAnswer `json:"message,omitempty"`
	Delta        *wireAnswer `json:"delta,omitempty"`
	FinishReason *string     `enums:"stop,length,content_filter" json:"finish_reason"`
} //	@name	ChatChoice

// wireAnswer is the assistant's text.
type wireAnswer struct {
	Role    string `example:"assistant" json:"role,omitempty"`
	Content string `json:"content"`
} //	@name	ChatAnswer

// wireUsage counts the tokens the answer used.
type wireUsage struct {
	PromptTokens     int `json:"prompt_tokens"`
	CompletionTokens int `json:"completion_tokens"`
	TotalTokens      int `json:"total_tokens"`
} //	@name	Usage

// chunkResponse is one server-sent event of a streamed answer.
type chunkResponse struct {
	ID      string       `json:"id"`
	Object  string       `example:"chat.completion.chunk" json:"object"`
	Created int64        `json:"created"`
	Model   string       `json:"model"`
	Choices []wireChoice `json:"choices"`
	// On the last chunk only.
	Usage *wireUsage `json:"usage,omitempty"`
} //	@name	ChatCompletionChunk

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
