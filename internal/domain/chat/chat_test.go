package chat

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func validRequest() Request {
	return Request{
		Model:    "gemini-3.8-flash",
		Messages: []Message{{Role: RoleSystem, Content: "be brief"}, {Role: RoleUser, Content: "hi"}},
	}
}

func TestRequest_Validate(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		modify  func(*Request)
		wantErr []error
	}{
		{name: "valid", modify: func(*Request) {}},
		{name: "valid with every option", modify: func(r *Request) {
			temperature, topP := 0.2, 0.9
			r.MaxTokens, r.Temperature, r.TopP = 256, &temperature, &topP
			r.Stop, r.Reasoning = []string{"a", "b", "c", "d"}, ReasoningMinimal
		}},
		{name: "no messages", modify: func(r *Request) { r.Messages = nil }, wantErr: []error{ErrNoMessages}},
		{name: "unknown role", modify: func(r *Request) { r.Messages[1].Role = "tool" }, wantErr: []error{ErrInvalidRole}},
		{name: "negative max tokens", modify: func(r *Request) { r.MaxTokens = -1 }, wantErr: []error{ErrInvalidMaxTokens}},
		{
			name:    "too many stops",
			modify:  func(r *Request) { r.Stop = make([]string, MaxStopSequences+1) },
			wantErr: []error{ErrTooManyStops},
		},
		{name: "every failure reported", modify: func(r *Request) {
			r.Messages[0].Role, r.MaxTokens, r.Stop = "", -5, make([]string, MaxStopSequences+1)
		}, wantErr: []error{ErrInvalidRole, ErrInvalidMaxTokens, ErrTooManyStops}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			request := validRequest()
			tc.modify(&request)
			err := request.Validate()
			if len(tc.wantErr) == 0 {
				require.NoError(t, err)
				return
			}
			for _, want := range tc.wantErr {
				require.ErrorIs(t, err, want)
			}
		})
	}
}

func TestRequest_ValidateNamesTheMessageIndex(t *testing.T) {
	t.Parallel()
	request := validRequest()
	request.Messages[1].Role = "tool"
	assert.ErrorContains(t, request.Validate(), "messages[1]")
}

func TestUsage_Total(t *testing.T) {
	t.Parallel()
	usage := Usage{PromptTokens: 30, CompletionTokens: 100, ReasoningTokens: 70}
	assert.Equal(t, 130, usage.Total(), "reasoning tokens are already part of completion tokens")
}

func TestEstimatePromptTokens(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name     string
		messages []Message
		want     int
	}{
		{name: "none", messages: nil, want: 0},
		{name: "one message", messages: []Message{{Role: RoleUser, Content: "abcd"}}, want: 9},
		{name: "rounds total characters up", messages: []Message{
			{Role: RoleSystem, Content: "abcdefgh"},
			{Role: RoleUser, Content: "a"},
		}, want: 19},
		{name: "counts characters, not bytes", messages: []Message{{Role: RoleUser, Content: "héllo"}}, want: 10},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tc.want, EstimatePromptTokens(tc.messages))
		})
	}
}
