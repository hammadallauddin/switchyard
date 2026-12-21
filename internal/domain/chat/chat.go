// Package chat is the provider-neutral model of a chat completion: the
// request an application sends, the response or stream chunks it gets back,
// and the token usage that budgets are charged for. Provider adapters
// translate to and from these types.
package chat

import (
	"errors"
	"fmt"
	"unicode/utf8"
)

// MaxStopSequences is the most stop sequences a request may carry; it is the
// smallest limit among supported providers (OpenAI allows 4).
const MaxStopSequences = 4

const (
	// charsPerToken is the rough characters-per-token ratio used to estimate
	// prompt size before the provider reports the real count.
	charsPerToken = 4
	// tokensPerMessage covers the role and formatting overhead of each message.
	tokensPerMessage = 8
)

// The roles a message can have.
const (
	RoleSystem    Role = "system"
	RoleUser      Role = "user"
	RoleAssistant Role = "assistant"
)

// The reasoning levels, from least to most thinking.
const (
	ReasoningDefault Reasoning = ""
	ReasoningMinimal Reasoning = "minimal"
	ReasoningLow     Reasoning = "low"
	ReasoningMedium  Reasoning = "medium"
	ReasoningHigh    Reasoning = "high"
)

// The finish reasons every provider's own reasons are mapped to.
const (
	FinishStop          FinishReason = "stop"
	FinishLength        FinishReason = "length"
	FinishContentFilter FinishReason = "content_filter"
)

// Validation errors returned by Request.Validate, wrapped with the field they concern.
var (
	ErrNoMessages       = errors.New("at least one message is required")
	ErrInvalidRole      = errors.New("role must be system, user or assistant")
	ErrInvalidMaxTokens = errors.New("max tokens must not be negative")
	ErrTooManyStops     = errors.New("too many stop sequences")
)

// Role says who wrote a message.
type Role string

// Message is one turn of the conversation.
type Message struct {
	Role    Role
	Content string
}

// Reasoning is how much a model may think before answering. The empty value
// leaves the provider's default.
type Reasoning string

// Request is a chat completion request. Zero MaxTokens and nil Temperature or
// TopP leave the provider's defaults.
type Request struct {
	Model       string
	Messages    []Message
	MaxTokens   int
	Temperature *float64
	TopP        *float64
	Stop        []string
	Reasoning   Reasoning
}

// FinishReason says why the model stopped generating.
type FinishReason string

// Usage is the token count of one completion. CompletionTokens includes
// ReasoningTokens, because providers bill thinking as output.
type Usage struct {
	PromptTokens     int
	CompletionTokens int
	ReasoningTokens  int
}

// Response is a complete, non-streamed answer.
type Response struct {
	ID           string
	Model        string
	Content      string
	FinishReason FinishReason
	Usage        Usage
}

// Chunk is one piece of a streamed answer. The last chunk carries the
// FinishReason and, when the provider reports it, Usage. A chunk with Err set
// ends the stream with that error.
type Chunk struct {
	Delta        string
	FinishReason FinishReason
	Usage        *Usage
	Err          error
}

// valid reports whether r is one of the known roles.
func (r Role) valid() bool {
	return r == RoleSystem || r == RoleUser || r == RoleAssistant
}

// Validate reports every rule the request breaks, joined into one error;
// each wraps one of the Err* sentinels and names the field.
func (r Request) Validate() error {
	var errs []error
	if len(r.Messages) == 0 {
		errs = append(errs, fmt.Errorf("messages: %w", ErrNoMessages))
	}
	for i, message := range r.Messages {
		if !message.Role.valid() {
			errs = append(errs, fmt.Errorf("messages[%d].role %q: %w", i, message.Role, ErrInvalidRole))
		}
	}
	if r.MaxTokens < 0 {
		errs = append(errs, fmt.Errorf("max_tokens %d: %w", r.MaxTokens, ErrInvalidMaxTokens))
	}
	if len(r.Stop) > MaxStopSequences {
		errs = append(errs, fmt.Errorf("stop has %d, at most %d: %w", len(r.Stop), MaxStopSequences, ErrTooManyStops))
	}
	return errors.Join(errs...)
}

// Total is the number of tokens billed: prompt plus completion.
func (u Usage) Total() int { return u.PromptTokens + u.CompletionTokens }

// EstimatePromptTokens estimates the prompt size before a call, for budget
// reservations: the characters of all messages divided by four, rounded up,
// plus eight tokens per message.
func EstimatePromptTokens(messages []Message) int {
	chars := 0
	for _, message := range messages {
		chars += utf8.RuneCountInString(message.Content)
	}
	return (chars+charsPerToken-1)/charsPerToken + tokensPerMessage*len(messages)
}
