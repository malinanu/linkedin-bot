// Package llm wraps the text models that write the posts (Gemini by default, Claude optional).
package llm

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
)

// Completer sends a system prompt plus alternating user/model turns and returns the reply text.
// jsonOut asks the model for a bare JSON object where the provider supports it.
type Completer interface {
	Complete(ctx context.Context, system string, turns []string, maxTokens int, jsonOut bool) (string, error)
	Name() string
}

// JSON adapts a Completer to content.LLM: it decodes and validates JSON replies, retrying on problems.
type JSON struct{ C Completer }

// CompleteJSON asks for a JSON object, decodes it into out and runs validate.
// On bad JSON or a failed check it retries with the problem quoted back, up to 3 attempts.
func (j JSON) CompleteJSON(ctx context.Context, system, prompt string, out any, validate func() error) error {
	turns := []string{prompt}
	var lastErr error
	for attempt := 0; attempt < 3; attempt++ {
		text, err := j.C.Complete(ctx, system, turns, 8192, true)
		if err != nil {
			return err
		}
		if err := json.Unmarshal([]byte(extractJSON(text)), out); err != nil {
			lastErr = fmt.Errorf("invalid JSON: %v", err)
		} else if err := validate(); err != nil {
			lastErr = err
		} else {
			return nil
		}
		turns = append(turns, text, "That reply was not usable: "+lastErr.Error()+". Reply again with only the corrected JSON object.")
	}
	return fmt.Errorf("%s: no valid reply after 3 attempts: %w", j.C.Name(), lastErr)
}

// extractJSON returns the outermost {...} block, tolerating code fences or stray prose.
func extractJSON(s string) string {
	start := strings.Index(s, "{")
	end := strings.LastIndex(s, "}")
	if start < 0 || end < start {
		return s
	}
	return s[start : end+1]
}
