package mockllm

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
)

// The generateContent methods the mock serves.
const (
	geminiGenerate = "generateContent"
	geminiStream   = "streamGenerateContent"
)

// geminiRequest is the part of a generateContent body the mock reads.
type geminiRequest struct {
	Contents          []geminiContent `json:"contents"`
	SystemInstruction *geminiContent  `json:"systemInstruction"`
}

type geminiContent struct {
	Role  string       `json:"role,omitempty"`
	Parts []geminiPart `json:"parts"`
}

type geminiPart struct {
	Text string `json:"text"`
}

type geminiResponse struct {
	ResponseID    string            `json:"responseId,omitempty"`
	ModelVersion  string            `json:"modelVersion,omitempty"`
	Candidates    []geminiCandidate `json:"candidates"`
	UsageMetadata *geminiUsage      `json:"usageMetadata,omitempty"`
}

type geminiCandidate struct {
	Content      geminiContent `json:"content"`
	FinishReason string        `json:"finishReason,omitempty"`
}

type geminiUsage struct {
	PromptTokenCount     int `json:"promptTokenCount"`
	CandidatesTokenCount int `json:"candidatesTokenCount"`
	TotalTokenCount      int `json:"totalTokenCount"`
}

// handleGemini serves POST /v1beta/models/{model}:{method}.
func (s *Server) handleGemini(w http.ResponseWriter, r *http.Request) {
	model, method, _ := strings.Cut(r.PathValue("call"), ":")
	if method != geminiGenerate && method != geminiStream {
		http.NotFound(w, r)
		return
	}
	var body geminiRequest
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		http.Error(w, "invalid json: "+err.Error(), http.StatusBadRequest)
		return
	}
	admitted := s.admit(w, r, model, writeGeminiError)
	if !admitted.proceed {
		return
	}
	id := fmt.Sprintf("mock-%d", admitted.sequence)
	if method == geminiStream {
		s.streamEvents(w, r, admitted.fault, s.geminiEvents(id, model, body), false)
		return
	}
	writeJSON(w, http.StatusOK, geminiChunk(id, model, s.config.Reply, s.geminiUsage(body)))
}

// geminiEvents is the reply as stream events; the last one finishes and
// carries the usage.
func (s *Server) geminiEvents(id, model string, body geminiRequest) []any {
	words := pieces(s.config.Reply)
	events := make([]any, 0, len(words))
	for index, word := range words {
		var usage *geminiUsage
		if index == len(words)-1 {
			usage = s.geminiUsage(body)
		}
		events = append(events, geminiChunk(id, model, word, usage))
	}
	return events
}

// geminiChunk is a response holding text; with usage it is the final one.
func geminiChunk(id, model, text string, usage *geminiUsage) geminiResponse {
	response := geminiResponse{
		ResponseID:    id,
		ModelVersion:  model,
		Candidates:    []geminiCandidate{{Content: geminiContent{Role: "model", Parts: []geminiPart{{Text: text}}}}},
		UsageMetadata: usage,
	}
	if usage != nil {
		response.Candidates[0].FinishReason = "STOP"
	}
	return response
}

// geminiUsage bills the prompt text and the reply.
func (s *Server) geminiUsage(body geminiRequest) *geminiUsage {
	var prompt strings.Builder
	if body.SystemInstruction != nil {
		writeParts(&prompt, body.SystemInstruction.Parts)
	}
	for _, content := range body.Contents {
		writeParts(&prompt, content.Parts)
	}
	usage := geminiUsage{PromptTokenCount: tokens(prompt.String()), CandidatesTokenCount: tokens(s.config.Reply)}
	usage.TotalTokenCount = usage.PromptTokenCount + usage.CandidatesTokenCount
	return &usage
}

func writeParts(text *strings.Builder, parts []geminiPart) {
	for _, p := range parts {
		text.WriteString(p.Text)
	}
}
