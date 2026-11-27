package llm

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestJSONRetriesOnInvalidWithAnthropic(t *testing.T) {
	replies := []string{"Sure! ```json\n{\"text\": \"\"}\n```", `{"text": "good"}`}
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("x-api-key") != "k" || r.Header.Get("anthropic-version") == "" {
			http.Error(w, "auth", 401)
			return
		}
		var req struct {
			Model    string
			Messages []struct{ Role, Content string }
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		if req.Model != "m" || len(req.Messages) != 1+2*calls {
			http.Error(w, "bad turns", 400)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"content": []map[string]string{{"type": "text", "text": replies[calls]}}, "stop_reason": "end_turn"})
		calls++
	}))
	defer srv.Close()
	c := NewAnthropic("k", "m")
	c.BaseURL = srv.URL
	var out struct{ Text string }
	err := JSON{C: c}.CompleteJSON(context.Background(), "sys", "write", &out, func() error {
		if out.Text == "" {
			return errors.New("text is empty")
		}
		return nil
	})
	if err != nil || out.Text != "good" || calls != 2 {
		t.Fatalf("err=%v out=%+v calls=%d", err, out, calls)
	}
}

func TestGeminiRequestAndThoughtParts(t *testing.T) {
	var got map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1beta/models/gemini-3.7-flash:generateContent" || r.Header.Get("x-goog-api-key") != "gk" || r.URL.Query().Get("key") != "" {
			http.Error(w, "bad request line: "+r.URL.String(), 400)
			return
		}
		_ = json.NewDecoder(r.Body).Decode(&got)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"candidates": []any{map[string]any{
				"content": map[string]any{"role": "model", "parts": []any{
					map[string]any{"text": "thinking about it", "thought": true},
					map[string]any{"text": `{"text":"hello"}`},
				}},
				"finishReason": "STOP",
			}},
		})
	}))
	defer srv.Close()
	g := NewGemini("gk", "gemini-3.7-flash")
	g.BaseURL = srv.URL
	var out struct{ Text string }
	if err := (JSON{C: g}).CompleteJSON(context.Background(), "be brief", "say hello", &out, func() error { return nil }); err != nil {
		t.Fatal(err)
	}
	if out.Text != "hello" {
		t.Fatalf("thought part leaked or text lost: %+v", out)
	}
	sys := got["systemInstruction"].(map[string]any)["parts"].([]any)[0].(map[string]any)["text"]
	gen := got["generationConfig"].(map[string]any)
	contents := got["contents"].([]any)
	if sys != "be brief" || gen["responseMimeType"] != "application/json" || len(contents) != 1 ||
		contents[0].(map[string]any)["role"] != "user" {
		t.Fatalf("request body: %v", got)
	}
}

func TestGeminiErrors(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Header.Get("x-goog-api-key") {
		case "limited":
			http.Error(w, `{"error":{"status":"RESOURCE_EXHAUSTED"}}`, 429)
		case "busy":
			http.Error(w, `{"error":{"code":503,"message":"This model is currently experiencing high demand. Spikes in demand are usually temporary. Please try again later.","status":"UNAVAILABLE"}}`, 503)
		case "badkey":
			http.Error(w, `{"error":{"code":400,"message":"API key not valid.","status":"INVALID_ARGUMENT"}}`, 403)
		case "nomodel":
			http.Error(w, `{"error":{"code":404,"message":"models/x is not found","status":"NOT_FOUND"}}`, 404)
		case "teapot":
			http.Error(w, `{"error":{"code":418,"message":"short and stout","status":"X"}}`, 418)
		case "blocked":
			_, _ = w.Write([]byte(`{"promptFeedback":{"blockReason":"SAFETY"}}`))
		default:
			_, _ = w.Write([]byte(`{"candidates":[{"content":{"parts":[{"text":"{\"a\":"}]},"finishReason":"MAX_TOKENS"}]}`))
		}
	}))
	defer srv.Close()
	for key, want := range map[string]string{
		"limited": "usage limit reached", "busy": "busy or temporarily unavailable", "badkey": "rejected the API key",
		"nomodel": "model name", "teapot": "HTTP 418): short and stout", "blocked": "blocked", "cut": "maxOutputTokens",
	} {
		g := NewGemini(key, "m")
		g.BaseURL = srv.URL
		_, err := g.Complete(context.Background(), "s", []string{"p"}, 100, true)
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: want %q in error, got %v", key, want, err)
		} else if strings.ContainsAny(err.Error(), "{}") {
			t.Errorf("%s: raw JSON leaked into error: %v", key, err)
		}
	}
}
