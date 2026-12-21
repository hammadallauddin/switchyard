package mockllm

import (
	"encoding/json"
	"net/http"
	"strings"
)

// sseDone is the data of OpenAI's final stream event.
const sseDone = "[DONE]"

// streamEvents writes events as server-sent events, pausing ChunkDelay
// between them, then the done marker when withDone is set. A fault with
// CutAfterChunks drops the connection after that many events, as a provider
// failing mid-answer would.
func (s *Server) streamEvents(w http.ResponseWriter, r *http.Request, fault Fault, events []any, withDone bool) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming unsupported", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	for index, event := range events {
		if index == fault.CutAfterChunks && fault.CutAfterChunks > 0 {
			panic(http.ErrAbortHandler) // net/http closes the connection without logging
		}
		if index > 0 && s.config.ChunkDelay > 0 && !wait(r, s.config.ChunkDelay) {
			return
		}
		encoded, err := json.Marshal(event)
		if err != nil {
			return // the mock's own types always encode
		}
		writeEvent(w, flusher, string(encoded))
	}
	if withDone {
		writeEvent(w, flusher, sseDone)
	}
}

// writeEvent writes one data event and flushes it to the client.
func writeEvent(w http.ResponseWriter, flusher http.Flusher, data string) {
	_, _ = w.Write([]byte("data: " + data + "\n\n")) // a client that hung up needs nothing more
	flusher.Flush()
}

// pieces splits the reply into the chunks it streams in: one per word,
// keeping the spaces, and one empty chunk for an empty reply.
func pieces(reply string) []string {
	words := strings.SplitAfter(reply, " ")
	kept := words[:0]
	for _, word := range words {
		if word != "" {
			kept = append(kept, word)
		}
	}
	if len(kept) == 0 {
		return []string{""}
	}
	return kept
}
