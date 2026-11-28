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
	promo := &content.Promo{Product: content.PromoProduct{Name: "Trunc", Link: "https://trunc.site"},
		Angles: []content.PromoAngle{{ID: "utm", Audience: "marketers", Angle: "campaigns"}}}
	cfg.PromoDays, cfg.PromoTimes = map[time.Weekday]bool{time.Wednesday: true}, []config.Clock{{Hour: 10, Minute: 15}}
	s := &Server{Cfg: cfg, Bot: &bot.Bot{Promo: promo}, Log: slog.New(slog.NewTextHandler(io.Discard, nil)), Model: "test"}
	s.Handler()

	at := time.Date(2026, 12, 1, 10, 0, 0, 0, loc)
	posts := []*store.Post{
		{ID: 1, Kind: store.KindProject, Status: store.StatusDraft, ScheduledAt: at, Body: "p", ProjectID: "a", ImageFile: "a.jpg", ArticleURL: "https://a"},
		{ID: 2, Kind: store.KindNews, Status: store.StatusApproved, ScheduledAt: at, Body: "n", Manual: true, ArticleURL: "https://n", ArticleTitle: "T"},
		{ID: 3, Kind: store.KindPoll, Status: store.StatusFailed, ScheduledAt: at, Body: "q", PollQuestion: "Q?", PollOptions: []string{"A", "B"}, PollDuration: "THREE_DAYS"},
		{ID: 6, Kind: store.KindPromo, Status: store.StatusDraft, ScheduledAt: at, Body: "promo", PromoAngle: "utm", ImageFile: "t.jpg", ArticleURL: "https://trunc.site"},
	}
	history := []*store.Post{
		{ID: 4, Kind: store.KindProject, Status: store.StatusSkipped, ScheduledAt: at, Body: "skipped one"},
		{ID: 5, Kind: store.KindNews, Status: store.StatusPublished, ScheduledAt: at, Body: "live", LinkedInURN: "urn:li:share:1"},
	}
	var buf bytes.Buffer
	err := s.tpl.ExecuteTemplate(&buf, "index.html", pageData{
		Cfg: cfg, Model: "test", CSRF: "c", Queue: posts, History: history,
		Projects: []content.Project{{ID: "a", Name: "Alpha"}}, Promo: promo, Schedule: schedule(cfg, true),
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
	// Add to queue: type as radios (project picked); project and angle pickers in their own conditional steps.
	if n := strings.Count(html, `type="radio" name="kind"`); n != 4 {
		t.Errorf("want 4 kind radios, got %d", n)
	}
	for _, want := range []string{`value="promo"> Trunc promo`, `class="step step-angle"`, `name="angle"`, "Try it: https://trunc.site", "angle: utm", "Promos on Wed at 10:15"} {
		if !strings.Contains(html, want) {
			t.Errorf("index.html missing %q", want)
		}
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
		if p.Kind == store.KindPromo && !strings.Contains(buf.String(), `name="promo_angle" value="utm"`) {
			t.Error("promo preview doesn't carry its angle to the queue")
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
