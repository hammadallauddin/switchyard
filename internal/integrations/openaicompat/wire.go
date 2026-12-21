package openaicompat

import "github.com/hammadallauddin/switchyard/internal/domain/chat"

// chatRequest is the /chat/completions request body. OpenAI itself wants
// max_completion_tokens (max_tokens is deprecated there and rejected by its
// reasoning models); other compatible servers still read max_tokens.
type chatRequest struct {
	Model               string         `json:"model"`
	Messages            []message      `json:"messages"`
	MaxTokens           int            `json:"max_tokens,omitempty"`
	MaxCompletionTokens int            `json:"max_completion_tokens,omitempty"`
	Temperature         *float64       `json:"temperature,omitempty"`
	TopP                *float64       `json:"top_p,omitempty"`
	Stop                []string       `json:"stop,omitempty"`
	ReasoningEffort     string         `json:"reasoning_effort,omitempty"`
	Stream              bool           `json:"stream,omitempty"`
	StreamOptions       *streamOptions `json:"stream_options,omitempty"`
}

type message struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

// chatResponse is the /chat/completions response body.
type chatResponse struct {
	ID      string   `json:"id"`
	Model   string   `json:"model"`
	Choices []choice `json:"choices"`
	Usage   usage    `json:"usage"`
}

type choice struct {
	Message      message `json:"message"`
	FinishReason string  `json:"finish_reason"`
}

// usage reports completion tokens with reasoning tokens already included.
type usage struct {
	PromptTokens            int `json:"prompt_tokens"`
	CompletionTokens        int `json:"completion_tokens"`
	CompletionTokensDetails struct {
		ReasoningTokens int `json:"reasoning_tokens"`
	} `json:"completion_tokens_details"`
}

// errorResponse is the body of a failed call. Compatible servers vary, so
// only the message and type are read.
type errorResponse struct {
	Error struct {
		Message string `json:"message"`
		Type    string `json:"type"`
	} `json:"error"`
}

// toWire translates a chat request. Only OpenAI itself gets
// max_completion_tokens and reasoning_effort; other servers get max_tokens
// and no reasoning field, which many of them would reject.
func toWire(request chat.Request, openAI bool) chatRequest {
	body := chatRequest{
		Model:       request.Model,
		Messages:    make([]message, 0, len(request.Messages)),
		Temperature: request.Temperature,
		TopP:        request.TopP,
		Stop:        request.Stop,
	}
	for _, m := range request.Messages {
		body.Messages = append(body.Messages, message{Role: string(m.Role), Content: m.Content})
	}
	if openAI {
		body.MaxCompletionTokens = request.MaxTokens
		body.ReasoningEffort = string(request.Reasoning)
	} else {
		body.MaxTokens = request.MaxTokens
	}
	return body
}

// streamOptions asks for a final usage-only chunk in a stream.
type streamOptions struct {
	IncludeUsage bool `json:"include_usage"`
}

// streamChunk is one event of a streamed chat completion. The usage-only
// chunk at the end has no choices.
type streamChunk struct {
	Choices []streamChoice `json:"choices"`
	Usage   *usage         `json:"usage"`
}

type streamChoice struct {
	Delta        message `json:"delta"`
	FinishReason string  `json:"finish_reason"`
}

// fromWire translates a response, using the first choice.
func fromWire(body chatResponse, requestedModel string) chat.Response {
	response := chat.Response{
		ID:           body.ID,
		Model:        body.Model,
		FinishReason: chat.FinishStop,
		Usage:        toUsage(body.Usage),
	}
	if response.Model == "" {
		response.Model = requestedModel
	}
	if len(body.Choices) > 0 {
		response.Content = body.Choices[0].Message.Content
		response.FinishReason = mapFinishReason(body.Choices[0].FinishReason)
	}
	return response
}

// toUsage translates token counts; reasoning tokens are already inside
// the completion tokens.
func toUsage(wire usage) chat.Usage {
	return chat.Usage{
		PromptTokens:     wire.PromptTokens,
		CompletionTokens: wire.CompletionTokens,
		ReasoningTokens:  wire.CompletionTokensDetails.ReasoningTokens,
	}
}

// mapFinishReason maps OpenAI's finish reasons; tool calls are out of scope
// and count as a normal stop.
func mapFinishReason(reason string) chat.FinishReason {
	switch reason {
	case "length":
		return chat.FinishLength
	case "content_filter":
		return chat.FinishContentFilter
	default:
		return chat.FinishStop
	}
}
