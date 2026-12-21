package mockllm

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"time"
)

const (
	// faultMessage is the error message of every injected failure.
	faultMessage = "mock fault"
	// faultRetryAfter is the wait a 429 fault asks for.
	faultRetryAfter = time.Second
	minFaultStatus  = 400
	maxFaultStatus  = 599
)

// Reasons the control API rejects a fault.
var (
	errFaultStatus   = errors.New("status must be 4xx or 5xx")
	errFaultNegative = errors.New("times, delay_ms and cut_after_chunks must not be negative")
	errFaultNoEffect = errors.New("set status, delay_ms or cut_after_chunks")
)

// Fault is a failure to inject, posted as JSON to /_mock/faults. It applies
// to requests for Match (every model when empty), Times times (forever when
// 0): wait DelayMS, then fail with Status if set, or, for a stream, stop
// after CutAfterChunks chunks if set.
type Fault struct {
	Match          string `json:"match"`
	Status         int    `json:"status"`
	Times          int    `json:"times"`
	DelayMS        int    `json:"delay_ms"`
	CutAfterChunks int    `json:"cut_after_chunks"`
}

// activeFault is a stored fault and how many uses it has left.
type activeFault struct {
	fault     Fault
	remaining int // meaningful only when fault.Times > 0
}

// errorWriter writes a failure in one provider API's error format.
type errorWriter func(w http.ResponseWriter, status int)

// validate reports every reason the fault is unusable.
func (f Fault) validate() error {
	var errs []error
	if !f.validStatus() {
		errs = append(errs, fmt.Errorf("status %d: %w", f.Status, errFaultStatus))
	}
	if f.hasNegative() {
		errs = append(errs, errFaultNegative)
	}
	if f.Status == 0 && f.DelayMS == 0 && f.CutAfterChunks == 0 {
		errs = append(errs, errFaultNoEffect)
	}
	return errors.Join(errs...)
}

// validStatus reports whether Status is unset or a 4xx/5xx code.
func (f Fault) validStatus() bool {
	return f.Status == 0 || (f.Status >= minFaultStatus && f.Status <= maxFaultStatus)
}

func (f Fault) hasNegative() bool {
	return f.Times < 0 || f.DelayMS < 0 || f.CutAfterChunks < 0
}

func (s *Server) handleAddFault(w http.ResponseWriter, r *http.Request) {
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	var fault Fault
	if err := decoder.Decode(&fault); err != nil {
		http.Error(w, "invalid json: "+err.Error(), http.StatusBadRequest)
		return
	}
	if err := fault.validate(); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	s.mu.Lock()
	s.faults = append(s.faults, &activeFault{fault: fault, remaining: fault.Times})
	s.mu.Unlock()
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleClearFaults(w http.ResponseWriter, _ *http.Request) {
	s.mu.Lock()
	s.faults = nil
	s.mu.Unlock()
	w.WriteHeader(http.StatusNoContent)
}

// takeFault returns the first fault for model and uses it up once.
func (s *Server) takeFault(model string) (Fault, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for index, active := range s.faults {
		if active.fault.Match != "" && active.fault.Match != model {
			continue
		}
		if active.fault.Times > 0 {
			active.remaining--
			if active.remaining == 0 {
				s.faults = slices.Delete(s.faults, index, index+1)
			}
		}
		return active.fault, true
	}
	return Fault{}, false
}

// admission is the outcome of admit for one request.
type admission struct {
	sequence int   // the request's number, used in response ids
	fault    Fault // the fault applied, zero if none; streams read CutAfterChunks
	proceed  bool  // false when the response is already written or the client has gone
}

// admit counts a request for model and applies any delay or status fault.
func (s *Server) admit(w http.ResponseWriter, r *http.Request, model string, writeError errorWriter) admission {
	sequence := s.record(model)
	fault, found := s.takeFault(model)
	if !found {
		return admission{sequence: sequence, proceed: true}
	}
	if fault.DelayMS > 0 && !wait(r, time.Duration(fault.DelayMS)*time.Millisecond) {
		return admission{sequence: sequence, fault: fault}
	}
	if fault.Status != 0 {
		writeError(w, fault.Status)
		return admission{sequence: sequence, fault: fault}
	}
	return admission{sequence: sequence, fault: fault, proceed: true}
}

// wait pauses for delay; it returns false if the client hangs up first.
func wait(r *http.Request, delay time.Duration) bool {
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-timer.C:
		return true
	case <-r.Context().Done():
		return false
	}
}

// writeGeminiError writes a google.rpc.Status body; a 429 carries RetryInfo.
func writeGeminiError(w http.ResponseWriter, status int) {
	type detail struct {
		Type       string `json:"@type"`
		RetryDelay string `json:"retryDelay"`
	}
	body := struct {
		Error struct {
			Code    int      `json:"code"`
			Message string   `json:"message"`
			Status  string   `json:"status"`
			Details []detail `json:"details,omitempty"`
		} `json:"error"`
	}{}
	body.Error.Code, body.Error.Message, body.Error.Status = status, faultMessage, geminiStatusName(status)
	if status == http.StatusTooManyRequests {
		retryInfo := detail{Type: "type.googleapis.com/google.rpc.RetryInfo", RetryDelay: faultRetryAfter.String()}
		body.Error.Details = []detail{retryInfo}
	}
	writeJSON(w, status, body)
}

// writeOpenAIError writes an OpenAI error body; a 429 carries Retry-After.
func writeOpenAIError(w http.ResponseWriter, status int) {
	body := struct {
		Error struct {
			Message string `json:"message"`
			Type    string `json:"type"`
		} `json:"error"`
	}{}
	body.Error.Message, body.Error.Type = faultMessage, "mock_fault"
	if status == http.StatusTooManyRequests {
		w.Header().Set("Retry-After", strconv.Itoa(int(faultRetryAfter/time.Second)))
	}
	writeJSON(w, status, body)
}

// geminiStatusName is the google.rpc code Gemini puts next to an HTTP status.
func geminiStatusName(status int) string {
	switch status {
	case http.StatusBadRequest:
		return "INVALID_ARGUMENT"
	case http.StatusUnauthorized:
		return "UNAUTHENTICATED"
	case http.StatusForbidden:
		return "PERMISSION_DENIED"
	case http.StatusTooManyRequests:
		return "RESOURCE_EXHAUSTED"
	case http.StatusServiceUnavailable:
		return "UNAVAILABLE"
	case http.StatusGatewayTimeout:
		return "DEADLINE_EXCEEDED"
	default:
		return "INTERNAL"
	}
}
