package llm

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// Gemini calls the Gemini Developer API (Google AI Studio key).
type Gemini struct {
	APIKey  string
	Model   string
	BaseURL string
	HTTP    *http.Client
}

func NewGemini(apiKey, model string) *Gemini {
	return &Gemini{APIKey: apiKey, Model: model, BaseURL: "https://generativelanguage.googleapis.com", HTTP: &http.Client{Timeout: 180 * time.Second}}
}

func (g *Gemini) Name() string { return "Gemini (" + g.Model + ")" }

type geminiPart struct {
	Text    string `json:"text,omitempty"`
	Thought bool   `json:"thought,omitempty"`
}

type geminiContent struct {
	Role  string       `json:"role,omitempty"`
	Parts []geminiPart `json:"parts"`
}

func (g *Gemini) Complete(ctx context.Context, system string, turns []string, maxTokens int, jsonOut bool) (string, error) {
	contents := make([]geminiContent, len(turns))
	for i, t := range turns {
		role := "user"
		if i%2 == 1 {
			role = "model"
		}
		contents[i] = geminiContent{Role: role, Parts: []geminiPart{{Text: t}}}
	}
	gen := map[string]any{"maxOutputTokens": maxTokens, "temperature": 0.8}
	if jsonOut {
		gen["responseMimeType"] = "application/json"
	}
	body, _ := json.Marshal(map[string]any{
		"systemInstruction": geminiContent{Parts: []geminiPart{{Text: system}}},
		"contents":          contents,
		"generationConfig":  gen,
	})
	endpoint := g.BaseURL + "/v1beta/models/" + url.PathEscape(g.Model) + ":generateContent"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return "", err
	}
	req.Header.Set("x-goog-api-key", g.APIKey) // header, so the key never lands in proxy/access logs
	req.Header.Set("Content-Type", "application/json")

	resp, err := g.HTTP.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if resp.StatusCode != http.StatusOK {
		msg := strings.TrimSpace(string(data))
		if resp.StatusCode == http.StatusTooManyRequests {
			msg = "free-tier rate limit or daily quota reached (429); it retries in 10 minutes. " + msg
		}
		return "", fmt.Errorf("gemini: HTTP %d: %s", resp.StatusCode, msg)
	}
	var out struct {
		Candidates []struct {
			Content      geminiContent `json:"content"`
			FinishReason string        `json:"finishReason"`
		} `json:"candidates"`
		PromptFeedback struct {
			BlockReason string `json:"blockReason"`
		} `json:"promptFeedback"`
	}
	if err := json.Unmarshal(data, &out); err != nil {
		return "", fmt.Errorf("gemini: decode: %w", err)
	}
	if out.PromptFeedback.BlockReason != "" {
		return "", fmt.Errorf("gemini: prompt blocked (%s)", out.PromptFeedback.BlockReason)
	}
	if len(out.Candidates) == 0 {
		return "", fmt.Errorf("gemini: empty response")
	}
	c := out.Candidates[0]
	var sb strings.Builder
	for _, p := range c.Content.Parts {
		if !p.Thought {
			sb.WriteString(p.Text)
		}
	}
	switch c.FinishReason {
	case "", "STOP":
	case "MAX_TOKENS":
		return "", fmt.Errorf("gemini: reply hit maxOutputTokens")
	default:
		if sb.Len() == 0 {
			return "", fmt.Errorf("gemini: no text (finishReason %s)", c.FinishReason)
		}
	}
	return sb.String(), nil
}
