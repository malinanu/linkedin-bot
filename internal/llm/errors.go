package llm

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
)

// APIError is a failed call to a model provider. Error() is written for the admin page and
// alert emails (plain English, no raw JSON); Status and Message keep the details for debugging.
type APIError struct {
	Provider string // "Gemini" or "Claude"
	Status   int
	Message  string // the provider's own error message, if it sent one
}

func (e *APIError) Error() string {
	p := e.Provider
	switch e.Status {
	case http.StatusTooManyRequests:
		return p + " usage limit reached (free-tier rate limit or daily quota). Scheduled drafts retry automatically in 10 minutes; if it keeps happening, the daily quota is used up and resets overnight (Pacific time)."
	case 529, http.StatusServiceUnavailable, http.StatusBadGateway, http.StatusGatewayTimeout, http.StatusInternalServerError:
		return p + " is busy or temporarily unavailable on its side. This usually clears within minutes: scheduled drafts retry automatically in 10 minutes, or try the button again shortly."
	case http.StatusUnauthorized, http.StatusForbidden:
		return p + " rejected the API key. Check the key in the stack settings (GEMINI_API_KEY / ANTHROPIC_API_KEY) and that it is still active."
	case http.StatusNotFound:
		return p + " doesn't recognise the model name. Check GEMINI_MODEL / ANTHROPIC_MODEL in the stack settings."
	case http.StatusBadRequest:
		return p + " rejected the request" + suffix(e.Message)
	default:
		return fmt.Sprintf("%s returned an unexpected error (HTTP %d)%s", p, e.Status, suffix(e.Message))
	}
}

func suffix(msg string) string {
	if msg == "" {
		return "."
	}
	return ": " + msg
}

// newAPIError pulls the human-readable message out of a provider's JSON error body
// (both Gemini and Anthropic use {"error":{"message":...}}) instead of keeping the raw JSON.
func newAPIError(provider string, status int, body []byte) *APIError {
	var parsed struct {
		Error struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	msg := ""
	if json.Unmarshal(body, &parsed) == nil {
		msg = parsed.Error.Message
	}
	if plain := strings.TrimSpace(string(body)); msg == "" && plain != "" && !strings.HasPrefix(plain, "{") && len(plain) <= 200 {
		msg = plain // short plain-text body: keep it; never echo raw JSON
	}
	return &APIError{Provider: provider, Status: status, Message: msg}
}

// networkError explains a call that never got an HTTP response.
func networkError(provider string, err error) error {
	if errors.Is(err, context.DeadlineExceeded) || strings.Contains(err.Error(), "Client.Timeout") {
		return fmt.Errorf("%s took too long to answer (timed out). It's usually busy; try again in a few minutes", provider)
	}
	if errors.Is(err, context.Canceled) {
		return err
	}
	return fmt.Errorf("couldn't reach %s (network problem from the server): %w", provider, err)
}
