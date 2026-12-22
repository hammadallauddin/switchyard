package rest

import (
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/hammadallauddin/switchyard/internal/app/admin"
	"github.com/hammadallauddin/switchyard/internal/domain/chat"
	"github.com/hammadallauddin/switchyard/internal/domain/tenancy"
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

// createTeamRequest creates a team.
type createTeamRequest struct {
	// Unique short name: 3-40 lowercase letters, digits and hyphens, starting with a letter.
	Slug string `example:"support-assist" json:"slug" validate:"required"`
	// Display name, 1-100 characters.
	Name string `example:"Support Assist" json:"name" validate:"required"`
	// Requests per second the team may send, 1-10000.
	RPS int `example:"20" json:"rps" maximum:"10000" minimum:"1"`
	// Most requests in a burst; at least rps, at most 20000.
	Burst int `example:"40" json:"burst" maximum:"20000" minimum:"1"`
	// Monthly budget in micro-dollars (1 USD = 1000000).
	BudgetMicros int64 `example:"300000000" json:"budget_micros" minimum:"0"`
} //	@name	CreateTeamRequest

// updateTeamRequest changes a team; fields left out stay as they are.
type updateTeamRequest struct {
	// New requests per second; give burst with it.
	RPS *int `example:"50" json:"rps,omitempty" maximum:"10000" minimum:"1"`
	// New burst; give rps with it.
	Burst *int `example:"100" json:"burst,omitempty" maximum:"20000" minimum:"1"`
	// New monthly budget in micro-dollars.
	BudgetMicros *int64 `example:"150000000" json:"budget_micros,omitempty" minimum:"0"`
} //	@name	UpdateTeamRequest

// teamResponse is a team.
type teamResponse struct {
	ID           string     `example:"0193f1c2-7b1e-7cc0-9a3e-1f2d3c4b5a69" json:"id"`
	Slug         string     `example:"support-assist"                       json:"slug"`
	Name         string     `example:"Support Assist"                       json:"name"`
	RPS          int        `example:"20"                                   json:"rps"`
	Burst        int        `example:"40"                                   json:"burst"`
	BudgetMicros int64      `example:"300000000"                            json:"budget_micros"`
	CreatedAt    time.Time  `json:"created_at"`
	ArchivedAt   *time.Time `json:"archived_at,omitempty"` // set once archived
} //	@name	Team

// teamList is every team, oldest first.
type teamList struct {
	Data []teamResponse `json:"data"`
} //	@name	TeamList

// issueKeyRequest issues an API key.
type issueKeyRequest struct {
	// What the team calls the key, 1-100 characters.
	Name string `example:"ci" json:"name" validate:"required"`
	// When the key stops working (RFC 3339, in the future); left out, it never expires.
	ExpiresAt *time.Time `json:"expires_at,omitempty"`
} //	@name	IssueKeyRequest

// keyResponse is an API key, without the key itself.
type keyResponse struct {
	ID     string `example:"0193f1c2-8c2f-7dd1-8b4f-2e3d4c5b6a70" json:"id"`
	TeamID string `example:"0193f1c2-7b1e-7cc0-9a3e-1f2d3c4b5a69" json:"team_id"`
	Name   string `example:"ci"                                   json:"name"`
	// The key's first characters, to tell keys apart.
	Prefix    string     `example:"sk-sy-4fK2"        json:"prefix"`
	CreatedAt time.Time  `json:"created_at"`
	ExpiresAt *time.Time `json:"expires_at,omitempty"`
	RevokedAt *time.Time `json:"revoked_at,omitempty"`
	// Whether the key works now: not revoked and not expired.
	Active bool `example:"true" json:"active"`
} //	@name	APIKey

// issuedKeyResponse is a new key with the key itself, shown this once.
type issuedKeyResponse struct {
	keyResponse

	// The key. Store it now: it is never shown again.
	Key string `example:"sk-sy-4fK2..." json:"key"`
} //	@name	IssuedAPIKey

// keyList is a team's keys, oldest first.
type keyList struct {
	Data []keyResponse `json:"data"`
} //	@name	APIKeyList

func (u updateTeamRequest) toChanges() (admin.TeamChanges, error) {
	changes := admin.TeamChanges{BudgetMicros: u.BudgetMicros}
	switch {
	case u.RPS != nil && u.Burst != nil:
		changes.Limits = &tenancy.Limits{RPS: *u.RPS, Burst: *u.Burst}
	case u.RPS != nil || u.Burst != nil:
		return admin.TeamChanges{}, errLimitsTogether
	}
	return changes, nil
}

func toTeamResponse(team *tenancy.Team) teamResponse {
	limits := team.Limits()
	return teamResponse{
		ID: team.ID(), Slug: team.Slug(), Name: team.Name(), RPS: limits.RPS, Burst: limits.Burst,
		BudgetMicros: team.BudgetMicros(), CreatedAt: team.CreatedAt(), ArchivedAt: optionalTime(team.ArchivedAt()),
	}
}

func toKeyResponse(key *tenancy.APIKey, now time.Time) keyResponse {
	return keyResponse{
		ID: key.ID(), TeamID: key.TeamID(), Name: key.Name(), Prefix: key.Prefix(), CreatedAt: key.CreatedAt(),
		ExpiresAt: optionalTime(key.ExpiresAt()), RevokedAt: optionalTime(key.RevokedAt()), Active: key.Active(now),
	}
}

// optionalTime leaves a zero time out of the JSON.
func optionalTime(t time.Time) *time.Time {
	if t.IsZero() {
		return nil
	}
	return &t
}

// monthSpendResponse is what a team spent in a month.
type monthSpendResponse struct {
	TeamID     string `example:"0193f1c2-7b1e-7cc0-9a3e-1f2d3c4b5a69" json:"team_id"`
	Month      string `example:"2026-12"                              json:"month"`
	CostMicros int64  `example:"1250000"                              json:"cost_micros"` // micro-dollars
} //	@name	MonthSpend

// spendReportResponse totals spend over a period, by team, model or day.
type spendReportResponse struct {
	From    string       `example:"2026-12-01" json:"from"`
	To      string       `example:"2026-12-31" json:"to"`
	GroupBy string       `example:"team"       json:"group_by"`
	Data    []spendTotal `json:"data"` // ordered by group
} //	@name	SpendReport

// spendTotal is what one group spent over the period.
type spendTotal struct {
	// The team ID, the model (empty for calls every attempt failed) or the day (YYYY-MM-DD).
	Group            string `example:"0193f1c2-7b1e-7cc0-9a3e-1f2d3c4b5a69" json:"group"`
	PromptTokens     int64  `example:"12000"                                json:"prompt_tokens"`
	CompletionTokens int64  `example:"3400"                                 json:"completion_tokens"`
	CostMicros       int64  `example:"1250000"                              json:"cost_micros"` // micro-dollars
	Requests         int64  `example:"42"                                   json:"requests"`
} //	@name	SpendTotal

// keyActivityList is every key that has made a call, most recent first.
type keyActivityList struct {
	Data []keyActivity `json:"data"`
} //	@name	KeyActivityList

// keyActivity is when a key last made a call.
type keyActivity struct {
	KeyID      string    `example:"0193f1c2-8c2f-7dd1-8b4f-2e3d4c5b6a70" json:"key_id"`
	TeamID     string    `example:"0193f1c2-7b1e-7cc0-9a3e-1f2d3c4b5a69" json:"team_id"`
	LastUsedAt time.Time `json:"last_used_at"`
} //	@name	KeyActivity
