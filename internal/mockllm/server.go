// Package mockllm is a stand-in for the real LLM providers (Google Gemini,
// OpenAI and compatible servers), used by tests, the local Compose stack and
// the demo so they need no API keys and cost nothing. It speaks Gemini's
// generateContent and OpenAI's chat completions well enough for the
// adapters, counts the requests it gets per model, and can be told over HTTP
// to fail, slow down or cut a stream short, so failover can be proven on
// demand. It is test infrastructure, not part of the product.
package mockllm

import (
	"encoding/json"
	"maps"
	"net/http"
	"sync"
	"time"
	"unicode/utf8"
)

const (
	// DefaultReply is the answer used when Config.Reply is empty.
	DefaultReply = "Hello from mockllm."
	// charsPerToken is how the mock counts tokens: characters ÷ 4, rounded up.
	charsPerToken = 4
)

// Config sets what the mock answers.
type Config struct {
	Reply      string        // the answer to every request
	ChunkDelay time.Duration // the pause between streamed chunks
}

// Server is the mock. It is safe for concurrent use.
type Server struct {
	config  Config
	mu      sync.Mutex
	total   int
	byModel map[string]int
	faults  []*activeFault
}

// requestStats is the body of GET /_mock/requests.
type requestStats struct {
	Count   int            `json:"count"`
	ByModel map[string]int `json:"by_model"`
}

// NewServer returns a mock with no faults and no requests counted.
func NewServer(config Config) *Server {
	if config.Reply == "" {
		config.Reply = DefaultReply
	}
	return &Server{config: config, byModel: make(map[string]int)}
}

// Handler serves the provider APIs and the /_mock control API.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1beta/models/{call}", s.handleGemini)
	mux.HandleFunc("POST /v1/chat/completions", s.handleOpenAI)
	mux.HandleFunc("GET /_mock/requests", s.handleRequestStats)
	mux.HandleFunc("DELETE /_mock/requests", s.handleResetRequests)
	mux.HandleFunc("POST /_mock/faults", s.handleAddFault)
	mux.HandleFunc("DELETE /_mock/faults", s.handleClearFaults)
	return mux
}

// record counts a request for model and returns its sequence number.
func (s *Server) record(model string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.total++
	s.byModel[model]++
	return s.total
}

func (s *Server) handleRequestStats(w http.ResponseWriter, _ *http.Request) {
	s.mu.Lock()
	stats := requestStats{Count: s.total, ByModel: maps.Clone(s.byModel)}
	s.mu.Unlock()
	writeJSON(w, http.StatusOK, stats)
}

func (s *Server) handleResetRequests(w http.ResponseWriter, _ *http.Request) {
	s.mu.Lock()
	s.total = 0
	clear(s.byModel)
	s.mu.Unlock()
	w.WriteHeader(http.StatusNoContent)
}

// tokens counts text the way the mock bills it.
func tokens(text string) int {
	return (utf8.RuneCountInString(text) + charsPerToken - 1) / charsPerToken
}

// writeJSON writes body as JSON with status.
func writeJSON(w http.ResponseWriter, status int, body any) {
	encoded, err := json.Marshal(body)
	if err != nil {
		http.Error(w, "encode response: "+err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(encoded) // a client that hung up needs nothing more
}
