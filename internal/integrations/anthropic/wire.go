package anthropic

import (
	"strings"

	"github.com/hammadallauddin/switchyard/internal/domain/chat"
)

// defaultMaxTokens is sent when the request sets no limit, because the
// Messages API requires max_tokens.
const defaultMaxTokens = 16000

// messageRequest is the Messages API request body.
type messageRequest struct {
	Model         string        `json:"model"`
	System        string        `json:"system,omitempty"`
	Messages      []message     `json:"messages"`
	MaxTokens     int           `json:"max_tokens"`
	StopSequences []string      `json:"stop_sequences,omitempty"`
	OutputConfig  *outputConfig `json:"output_config,omitempty"`
	Stream        bool          `json:"stream,omitempty"`
}

type message struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

// outputConfig carries the effort level, which sets how much the model
// thinks.
type outputConfig struct {
	Effort string `json:"effort"`
}

// messageResponse is the Messages API response body.
type messageResponse struct {
	ID         string         `json:"id"`
	Model      string         `json:"model"`
	Content    []contentBlock `json:"content"`
	StopReason string         `json:"stop_reason"`
	Usage      usage          `json:"usage"`
}

type contentBlock struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

// usage counts tokens. input_tokens excludes cache writes and reads, so
// all three make up the prompt; output_tokens includes thinking.
type usage struct {
	InputTokens              int `json:"input_tokens"`
	CacheCreationInputTokens int `json:"cache_creation_input_tokens"`
	CacheReadInputTokens     int `json:"cache_read_input_tokens"`
	OutputTokens             int `json:"output_tokens"`
}

// errorResponse is the body of a failed call, and of a stream error event.
type errorResponse struct {
	Error apiError `json:"error"`
}

type apiError struct {
	Type    string `json:"type"`
	Message string `json:"message"`
}

// detail is "type: message", or fallback when the body said nothing.
func (e apiError) detail(fallback string) string {
	detail := e.Type
	if detail == "" {
		detail = fallback
	}
	if e.Message != "" {
		detail += ": " + e.Message
	}
	return detail
}

// toWire translates a request. System messages, wherever they are, are
// joined into the top-level system field.
func toWire(request chat.Request) messageRequest {
	body := messageRequest{
		Model:         request.Model,
		MaxTokens:     request.MaxTokens,
		StopSequences: request.Stop,
	}
	if body.MaxTokens == 0 {
		body.MaxTokens = defaultMaxTokens
	}
	var system []string
	for _, m := range request.Messages {
		if m.Role == chat.RoleSystem {
			system = append(system, m.Content)
			continue
		}
		body.Messages = append(body.Messages, message{Role: string(m.Role), Content: m.Content})
	}
	body.System = strings.Join(system, "\n\n")
	if effort := toEffort(request.Reasoning); effort != "" {
		body.OutputConfig = &outputConfig{Effort: effort}
	}
	return body
}

// toEffort maps the reasoning level; Anthropic has no minimal level, so
// minimal becomes low. The default sends nothing and lets the model choose.
func toEffort(reasoning chat.Reasoning) string {
	switch reasoning {
	case chat.ReasoningMinimal, chat.ReasoningLow:
		return "low"
	case chat.ReasoningMedium, chat.ReasoningHigh:
		return string(reasoning)
	case chat.ReasoningDefault:
	}
	return ""
}

// fromWire translates a response; thinking blocks are not answer text.
func fromWire(body messageResponse, requestedModel string) chat.Response {
	response := chat.Response{
		ID:           body.ID,
		Model:        body.Model,
		FinishReason: mapStopReason(body.StopReason),
		Usage:        body.Usage.toChat(),
	}
	if response.Model == "" {
		response.Model = requestedModel
	}
	var text strings.Builder
	for _, block := range body.Content {
		if block.Type == "text" {
			text.WriteString(block.Text)
		}
	}
	response.Content = text.String()
	return response
}

// toChat translates token counts. Anthropic does not report thinking
// tokens apart, so ReasoningTokens stays zero.
func (u usage) toChat() chat.Usage {
	return chat.Usage{
		PromptTokens:     u.InputTokens + u.CacheCreationInputTokens + u.CacheReadInputTokens,
		CompletionTokens: u.OutputTokens,
	}
}

// mapStopReason maps stop reasons; tool use is out of scope and unknown
// reasons count as a normal stop.
func mapStopReason(reason string) chat.FinishReason {
	switch reason {
	case "max_tokens", "model_context_window_exceeded":
		return chat.FinishLength
	case "refusal":
		return chat.FinishContentFilter
	default:
		return chat.FinishStop
	}
}
