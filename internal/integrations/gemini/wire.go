package gemini

import (
	"strings"
	"time"

	"github.com/hammadallauddin/switchyard/internal/domain/chat"
)

// Gemini's names for the two conversation roles; system messages go to
// systemInstruction instead.
const (
	roleUser  = "user"
	roleModel = "model"
)

// retryInfoType marks the error detail that says how long to wait.
const retryInfoType = "type.googleapis.com/google.rpc.RetryInfo"

// generateRequest is the generateContent request body.
type generateRequest struct {
	Contents          []content         `json:"contents"`
	SystemInstruction *content          `json:"systemInstruction,omitempty"`
	GenerationConfig  *generationConfig `json:"generationConfig,omitempty"`
}

type content struct {
	Role  string `json:"role,omitempty"`
	Parts []part `json:"parts"`
}

type part struct {
	Text    string `json:"text"`
	Thought bool   `json:"thought,omitempty"`
}

// generationConfig holds the sampling options. MaxOutputTokens caps thinking
// and answer tokens together (Gemini thinking docs, 2026-12): a low cap can
// cut the answer short while the thinking is still billed.
type generationConfig struct {
	MaxOutputTokens int             `json:"maxOutputTokens,omitempty"`
	Temperature     *float64        `json:"temperature,omitempty"`
	TopP            *float64        `json:"topP,omitempty"`
	StopSequences   []string        `json:"stopSequences,omitempty"`
	ThinkingConfig  *thinkingConfig `json:"thinkingConfig,omitempty"`
}

type thinkingConfig struct {
	ThinkingLevel string `json:"thinkingLevel"`
}

// generateResponse is the generateContent response body.
type generateResponse struct {
	ResponseID     string          `json:"responseId"`
	ModelVersion   string          `json:"modelVersion"`
	Candidates     []candidate     `json:"candidates"`
	PromptFeedback *promptFeedback `json:"promptFeedback"`
	UsageMetadata  usageMetadata   `json:"usageMetadata"`
}

type candidate struct {
	Content      content `json:"content"`
	FinishReason string  `json:"finishReason"`
}

type promptFeedback struct {
	BlockReason string `json:"blockReason"`
}

type usageMetadata struct {
	PromptTokenCount     int `json:"promptTokenCount"`
	CandidatesTokenCount int `json:"candidatesTokenCount"`
	ThoughtsTokenCount   int `json:"thoughtsTokenCount"`
}

// errorResponse is the google.rpc.Status body of a failed call.
type errorResponse struct {
	Error struct {
		Message string        `json:"message"`
		Status  string        `json:"status"`
		Details []errorDetail `json:"details"`
	} `json:"error"`
}

type errorDetail struct {
	Type       string `json:"@type"`
	RetryDelay string `json:"retryDelay"` // a protobuf Duration such as "17s"
}

// retryDelay returns the wait a RetryInfo detail asks for, zero if none.
func (e errorResponse) retryDelay() time.Duration {
	for _, detail := range e.Error.Details {
		if detail.Type != retryInfoType {
			continue
		}
		if delay, err := time.ParseDuration(detail.RetryDelay); err == nil && delay > 0 {
			return delay
		}
	}
	return 0
}

// toWire translates a chat request into a generateContent body. Roles are
// already validated, so every message matches one case.
func toWire(request chat.Request) generateRequest {
	var body generateRequest
	var system []part
	for _, message := range request.Messages {
		switch message.Role {
		case chat.RoleSystem:
			system = append(system, part{Text: message.Content})
		case chat.RoleAssistant:
			body.Contents = append(body.Contents, content{Role: roleModel, Parts: []part{{Text: message.Content}}})
		case chat.RoleUser:
			body.Contents = append(body.Contents, content{Role: roleUser, Parts: []part{{Text: message.Content}}})
		}
	}
	if len(system) > 0 {
		body.SystemInstruction = &content{Parts: system}
	}
	body.GenerationConfig = toGenerationConfig(request)
	return body
}

// toGenerationConfig returns nil when the request sets no option, so Gemini
// applies its own defaults.
func toGenerationConfig(request chat.Request) *generationConfig {
	config := generationConfig{
		MaxOutputTokens: request.MaxTokens,
		Temperature:     request.Temperature,
		TopP:            request.TopP,
		StopSequences:   request.Stop,
	}
	if request.Reasoning != chat.ReasoningDefault {
		config.ThinkingConfig = &thinkingConfig{ThinkingLevel: strings.ToUpper(string(request.Reasoning))}
	}
	if config.MaxOutputTokens == 0 && config.Temperature == nil && config.TopP == nil &&
		len(config.StopSequences) == 0 && config.ThinkingConfig == nil {
		return nil
	}
	return &config
}

// fromWire translates a generateContent response. A prompt Gemini blocked
// arrives with no candidates and becomes an empty content_filter answer.
func fromWire(body generateResponse, requestedModel string) chat.Response {
	response := chat.Response{
		ID:    body.ResponseID,
		Model: body.ModelVersion,
		Usage: toUsage(body.UsageMetadata),
	}
	if response.Model == "" {
		response.Model = requestedModel
	}
	if len(body.Candidates) == 0 {
		response.FinishReason = chat.FinishContentFilter
		return response
	}
	first := body.Candidates[0]
	response.Content = answerText(first.Content.Parts)
	response.FinishReason = mapFinishReason(first.FinishReason)
	return response
}

// toUsage counts thinking tokens as output, as Gemini bills them.
func toUsage(usage usageMetadata) chat.Usage {
	return chat.Usage{
		PromptTokens:     usage.PromptTokenCount,
		CompletionTokens: usage.CandidatesTokenCount + usage.ThoughtsTokenCount,
		ReasoningTokens:  usage.ThoughtsTokenCount,
	}
}

// answerText joins the text parts, skipping the model's thoughts.
func answerText(parts []part) string {
	var text strings.Builder
	for _, p := range parts {
		if !p.Thought {
			text.WriteString(p.Text)
		}
	}
	return text.String()
}

// mapFinishReason maps Gemini's finish reasons; unknown ones count as a
// normal stop.
func mapFinishReason(reason string) chat.FinishReason {
	switch reason {
	case "MAX_TOKENS":
		return chat.FinishLength
	case "SAFETY", "RECITATION", "BLOCKLIST", "PROHIBITED_CONTENT", "SPII":
		return chat.FinishContentFilter
	default:
		return chat.FinishStop
	}
}
