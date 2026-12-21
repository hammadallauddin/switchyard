package mockllm

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
)

const geminiGenerate = "generateContent"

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
	if method != geminiGenerate {
		http.NotFound(w, r)
		return
	}
	var body geminiRequest
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		http.Error(w, "invalid json: "+err.Error(), http.StatusBadRequest)
		return
	}
	sequence, proceed := s.admit(w, r, model, writeGeminiError)
	if !proceed {
		return
	}
	writeJSON(w, http.StatusOK, geminiResponse{
		ResponseID:   fmt.Sprintf("mock-%d", sequence),
		ModelVersion: model,
		Candidates: []geminiCandidate{{
			Content:      geminiContent{Role: "model", Parts: []geminiPart{{Text: s.config.Reply}}},
			FinishReason: "STOP",
		}},
		UsageMetadata: s.geminiUsage(body),
	})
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
