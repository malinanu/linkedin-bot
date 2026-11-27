package web

import (
	"bytes"
	"io"
	"log/slog"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/malinanu/linkedin-bot/internal/bot"
	"github.com/malinanu/linkedin-bot/internal/config"
	"github.com/malinanu/linkedin-bot/internal/content"
	"github.com/malinanu/linkedin-bot/internal/store"
)

// Templates only fail at execution time, so render both pages with every post kind and status.
func TestTemplatesRender(t *testing.T) {
	loc, _ := time.LoadLocation("Asia/Colombo")
	cfg := &config.Config{Location: loc, Mode: config.ModeReview, DraftLead: 3 * time.Hour}
	s := &Server{Cfg: cfg, Bot: &bot.Bot{}, Log: slog.New(slog.NewTextHandler(io.Discard, nil)), Model: "test"}
	s.Handler()

	at := time.Date(2026, 12, 1, 10, 0, 0, 0, loc)
	posts := []*store.Post{
		{ID: 1, Kind: store.KindProject, Status: store.StatusDraft, ScheduledAt: at, Body: "p", ProjectID: "a", ImageFile: "a.jpg", ArticleURL: "https://a"},
		{ID: 2, Kind: store.KindNews, Status: store.StatusApproved, ScheduledAt: at, Body: "n", Manual: true, ArticleURL: "https://n", ArticleTitle: "T"},
		{ID: 3, Kind: store.KindPoll, Status: store.StatusFailed, ScheduledAt: at, Body: "q", PollQuestion: "Q?", PollOptions: []string{"A", "B"}, PollDuration: "THREE_DAYS"},
	}
	history := []*store.Post{
		{ID: 4, Kind: store.KindProject, Status: store.StatusSkipped, ScheduledAt: at, Body: "skipped one"},
		{ID: 5, Kind: store.KindNews, Status: store.StatusPublished, ScheduledAt: at, Body: "live", LinkedInURN: "urn:li:share:1"},
	}
	var buf bytes.Buffer
	err := s.tpl.ExecuteTemplate(&buf, "index.html", pageData{
		Cfg: cfg, Model: "test", CSRF: "c", Queue: posts, History: history,
		Projects: []content.Project{{ID: "a", Name: "Alpha"}}, Schedule: []string{"x"},
	})
	if err != nil {
		t.Fatal(err)
	}
	html := buf.String()
	for _, want := range []string{`action="/posts/new"`, `action="/posts/4/reschedule"`, `action="/posts/1/reschedule"`, `value="2026-12-01T10:00"`, `b-manual`} {
		if !strings.Contains(html, want) {
			t.Errorf("index.html missing %q", want)
		}
	}
	if strings.Contains(html, `action="/posts/5/reschedule"`) {
		t.Error("published posts must not offer Reschedule")
	}
	// Add to queue: type as three radios (project picked), project picker in its own conditional step.
	if n := strings.Count(html, `type="radio" name="kind"`); n != 3 {
		t.Errorf("want 3 kind radios, got %d", n)
	}
	if !strings.Contains(html, `name="kind" value="project" checked`) || !strings.Contains(html, `class="step step-project"`) {
		t.Error("Add to queue card: project radio not default or project step missing")
	}
	if out := os.Getenv("RENDER_OUT"); out != "" { // for eyeballing: RENDER_OUT=page.html go test ./internal/web/
		_ = os.WriteFile(out, buf.Bytes(), 0o644)
	}

	for _, p := range posts {
		buf.Reset()
		if err := s.tpl.ExecuteTemplate(&buf, "preview.html", previewData{CSRF: "c", Model: "m", Post: p, Text: p.Body}); err != nil {
			t.Fatalf("preview %s: %v", p.Kind, err)
		}
		if !strings.Contains(buf.String(), `action="/posts/from-preview"`) {
			t.Errorf("preview %s has no Add to queue form", p.Kind)
		}
	}
	buf.Reset()
	if err := s.tpl.ExecuteTemplate(&buf, "preview.html", previewData{CSRF: "c", Err: "Gemini is busy"}); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(buf.String(), "from-preview") {
		t.Error("failed preview must not offer Add to queue")
	}
}
