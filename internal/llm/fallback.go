package llm

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"
)

// Fallback tries each model in order and moves to the next one when a model is out of quota (429),
// busy (5xx) or unknown (404). On the free tier every Gemini model has its own quota, so a second
// model usually still has room when the first is used up.
//
// A model that ran out of quota is skipped for Cooldown, so later calls go straight to one that works.
type Fallback struct {
	Models   []Completer
	Cooldown time.Duration
	Now      func() time.Time

	mu      sync.Mutex
	resting map[int]time.Time // model index -> skip until
}

func (f *Fallback) Name() string {
	if len(f.Models) == 1 {
		return f.Models[0].Name()
	}
	return fmt.Sprintf("%s + %d fallback models", f.Models[0].Name(), len(f.Models)-1)
}

func (f *Fallback) names() string {
	names := make([]string, len(f.Models))
	for i, m := range f.Models {
		names[i] = m.Name()
	}
	return strings.Join(names, ", ")
}

func (f *Fallback) now() time.Time {
	if f.Now != nil {
		return f.Now()
	}
	return time.Now()
}

func (f *Fallback) Complete(ctx context.Context, system string, turns []string, maxTokens int, jsonOut bool) (string, error) {
	var firstErr error
	for pass := range 2 { // pass 1 ignores cooldowns, in case every model is resting
		for i, m := range f.Models {
			if pass == 0 && f.isResting(i) {
				continue
			}
			text, err := m.Complete(ctx, system, turns, maxTokens, jsonOut)
			if err == nil {
				return text, nil
			}
			if firstErr == nil {
				firstErr = err
			}
			if !shouldFallBack(err) || ctx.Err() != nil {
				return "", err
			}
			if isQuota(err) {
				f.rest(i)
			}
		}
		if firstErr != nil {
			break // every model that wasn't resting was tried and failed
		}
	}
	if len(f.Models) > 1 {
		return "", fmt.Errorf("%w Tried: %s.", firstErr, f.names())
	}
	return "", firstErr
}

func (f *Fallback) isResting(i int) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.now().Before(f.resting[i])
}

func (f *Fallback) rest(i int) {
	if f.Cooldown <= 0 {
		return
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.resting == nil {
		f.resting = map[int]time.Time{}
	}
	f.resting[i] = f.now().Add(f.Cooldown)
}

func shouldFallBack(err error) bool {
	var e *APIError
	if !errors.As(err, &e) {
		return false
	}
	switch e.Status {
	case http.StatusTooManyRequests, http.StatusNotFound,
		http.StatusInternalServerError, http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout, 529:
		return true
	}
	return false
}

func isQuota(err error) bool {
	var e *APIError
	return errors.As(err, &e) && e.Status == http.StatusTooManyRequests
}
