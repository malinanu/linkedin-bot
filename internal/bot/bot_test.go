package bot

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/malinanu/linkedin-bot/internal/config"
	"github.com/malinanu/linkedin-bot/internal/content"
	"github.com/malinanu/linkedin-bot/internal/linkedin"
	"github.com/malinanu/linkedin-bot/internal/notify"
	"github.com/malinanu/linkedin-bot/internal/secret"
	"github.com/malinanu/linkedin-bot/internal/store"
)

func testCfg(t *testing.T, mode config.Mode) *config.Config {
	loc, _ := time.LoadLocation("Asia/Colombo")
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "a.jpg"), []byte("img"), 0o644); err != nil {
		t.Fatal(err)
	}
	return &config.Config{
		BaseURL: "https://bot.test", Location: loc, Mode: mode,
		ProjectTimes: []config.Clock{{Hour: 8, Minute: 40}, {Hour: 18, Minute: 10}}, NewsTimes: []config.Clock{{Hour: 12, Minute: 35}}, PollTimes: []config.Clock{{Hour: 15, Minute: 20}},
		PollDays: map[time.Weekday]bool{time.Tuesday: true, time.Friday: true}, PollDuration: "THREE_DAYS",
		DraftLead: 3 * time.Hour, ReviewGrace: 2 * time.Hour, ImagesDir: dir,
	}
}

func TestSlots(t *testing.T) {
	cfg := testCfg(t, config.ModeAuto)
	// Tue 1 Dec 2026, 07:00 Colombo -> Wed 07:00
	from := time.Date(2026, 12, 1, 7, 0, 0, 0, cfg.Location)
	got := Slots(cfg, from, from.Add(24*time.Hour))
	var s []string
	for _, x := range got {
		s = append(s, string(x.Kind)+" "+x.At.In(cfg.Location).Format("Mon 15:04"))
	}
	want := "project Tue 08:40,news Tue 12:35,poll Tue 15:20,project Tue 18:10"
	if strings.Join(s, ",") != want {
		t.Fatalf("got %v\nwant %v", strings.Join(s, ","), want)
	}
	// Wednesday has no poll
	got = Slots(cfg, from.Add(24*time.Hour), from.Add(48*time.Hour))
	for _, x := range got {
		if x.Kind == store.KindPoll {
			t.Fatal("no poll on Wednesday")
		}
	}
	// Boundary: a slot exactly at `from` is excluded, at `to` included.
	at := time.Date(2026, 12, 1, 8, 40, 0, 0, cfg.Location)
	if n := len(Slots(cfg, at, at.Add(time.Minute))); n != 0 {
		t.Fatalf("slot at from should be excluded, got %d", n)
	}
	if n := len(Slots(cfg, at.Add(-time.Minute), at)); n != 1 {
		t.Fatalf("slot at to should be included, got %d", n)
	}
}

// ---- fakes ----

type fakeWriter struct{ calls int }

func (f *fakeWriter) ProjectPost(_ context.Context, p content.Project) (*content.Draft, error) {
	f.calls++
	return &content.Draft{Text: "About " + p.Name + " (v2)", Hashtags: []string{"Go", "SaaS"}}, nil
}
func (f *fakeWriter) NewsPost(_ context.Context, items []content.NewsItem) (*content.Draft, error) {
	f.calls++
	return &content.Draft{Choice: 0, Text: "News about " + items[0].Title, Hashtags: []string{"AI"}, ArticleTitle: items[0].Title, ArticleDesc: "desc"}, nil
}
func (f *fakeWriter) Poll(_ context.Context, _, _ []string) (*content.Draft, error) {
	f.calls++
	return &content.Draft{Text: "Curious:", Hashtags: []string{"Dev"}, Question: "Tabs or spaces?", Options: []string{"Tabs", "Spaces"}}, nil
}

type fakeLI struct {
	mu    sync.Mutex
	posts []string
	fail  error
}

func (f *fakeLI) UploadImage(context.Context, string, string, []byte) (string, error) {
	return "urn:li:image:1", nil
}
func (f *fakeLI) CreatePost(_ context.Context, _, _ string, commentary string, c *linkedin.Content) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.fail != nil {
		return "", f.fail
	}
	f.posts = append(f.posts, commentary)
	return "urn:li:share:" + string(rune('A'+len(f.posts))), nil
}

type captureNotify struct{ subjects []string }

func (c *captureNotify) Notify(_ context.Context, subject, _ string) {
	c.subjects = append(c.subjects, subject)
}

func newTestBot(t *testing.T, mode config.Mode, now *time.Time) (*Bot, *fakeLI, *captureNotify) {
	t.Helper()
	url := os.Getenv("TEST_DATABASE_URL")
	if url == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	box, _ := secret.New(make([]byte, 32))
	st, err := store.Open(ctx, url, box)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	if err := st.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	if err := st.ResetForTests(ctx); err != nil {
		t.Fatal(err)
	}
	li, nt := &fakeLI{}, &captureNotify{}
	cfg := testCfg(t, mode)
	b := &Bot{
		Cfg: cfg, Store: st, LinkedIn: li, Writer: &fakeWriter{}, Notify: nt,
		Log: slog.New(slog.NewTextHandler(io.Discard, nil)), Now: func() time.Time { return *now },
		Projects: []content.Project{
			{ID: "a", Name: "Alpha", Tagline: "t", Description: "d", Image: "a.jpg", Link: "https://alpha.example"},
			{ID: "b", Name: "Beta", Tagline: "t", Description: "d"},
			{ID: "c", Name: "Gamma", Tagline: "t", Description: "d"},
		},
		News: func(context.Context) ([]content.NewsItem, []error) {
			return []content.NewsItem{{Title: "Go 1.26 released", URL: "https://go.dev/blog/go1.26", Source: "Go blog", Published: *now}}, nil
		},
	}
	return b, li, nt
}

func connect(t *testing.T, b *Bot, expires time.Time) {
	if err := b.Store.SaveAccount(context.Background(), store.Account{AccessToken: "tok", ExpiresAt: expires, PersonURN: "urn:li:person:me", DisplayName: "Malin"}); err != nil {
		t.Fatal(err)
	}
}

func TestAutoModeDayFlow(t *testing.T) {
	ctx := context.Background()
	loc, _ := time.LoadLocation("Asia/Colombo")
	now := time.Date(2026, 12, 1, 6, 0, 0, 0, loc) // Tuesday
	b, li, _ := newTestBot(t, config.ModeAuto, &now)
	connect(t, b, now.Add(50*24*time.Hour))

	// Step through the day minute by minute (in 5-minute jumps for speed).
	for now.Before(time.Date(2026, 12, 1, 23, 0, 0, 0, loc)) {
		b.Tick(ctx)
		now = now.Add(5 * time.Minute)
	}
	if len(li.posts) != 4 {
		t.Fatalf("want 4 posts (2 projects, news, poll), got %d: %q", len(li.posts), li.posts)
	}
	if !strings.Contains(li.posts[0], `About Alpha \(v2\)`) || !strings.Contains(li.posts[0], "Live: https://alpha.example") ||
		!strings.HasSuffix(li.posts[0], `{hashtag|\#|Go} {hashtag|\#|SaaS}`) {
		t.Fatalf("project commentary: %q", li.posts[0])
	}
	if !strings.Contains(li.posts[1], "News about Go 1.26 released") {
		t.Fatalf("news commentary: %q", li.posts[1])
	}
	// Next day: news story already seen -> skipped, next project is Gamma.
	for now.Before(time.Date(2026, 12, 2, 13, 0, 0, 0, loc)) {
		b.Tick(ctx)
		now = now.Add(5 * time.Minute)
	}
	if len(li.posts) != 5 || !strings.Contains(li.posts[4], "About Gamma") {
		t.Fatalf("day 2: %q", li.posts)
	}
	hist, _ := b.Store.ListHistory(ctx, 50)
	var skippedNews bool
	for _, p := range hist {
		if p.Kind == store.KindNews && p.Status == store.StatusSkipped {
			skippedNews = true
		}
	}
	if !skippedNews {
		t.Fatal("repeat story should be skipped")
	}
	// All 3 projects used: the evening slot is skipped, not an error.
	for now.Before(time.Date(2026, 12, 2, 19, 0, 0, 0, loc)) {
		b.Tick(ctx)
		now = now.Add(5 * time.Minute)
	}
	if len(li.posts) != 5 {
		t.Fatalf("no projects left, want 5 posts, got %d", len(li.posts))
	}
}

func TestReviewModeExpiresAndPublishNow(t *testing.T) {
	ctx := context.Background()
	loc, _ := time.LoadLocation("Asia/Colombo")
	now := time.Date(2026, 12, 2, 6, 0, 0, 0, loc) // Wednesday, no poll
	b, li, nt := newTestBot(t, config.ModeReview, &now)
	connect(t, b, now.Add(50*24*time.Hour))

	b.Tick(ctx)
	q, _ := b.Store.ListQueue(ctx)
	if len(q) != 1 || q[0].Status != store.StatusDraft || q[0].ProjectID != "a" {
		t.Fatalf("want one project draft, got %+v", q)
	}
	if len(nt.subjects) == 0 || !strings.Contains(nt.subjects[0], "ready for review") {
		t.Fatalf("review email not sent: %v", nt.subjects)
	}
	// Not approved: after slot + grace it expires and the project returns to rotation.
	now = time.Date(2026, 12, 2, 10, 45, 0, 0, loc)
	b.Tick(ctx)
	if len(li.posts) != 0 {
		t.Fatal("unapproved draft must not be posted")
	}
	p, _ := b.Store.GetPost(ctx, q[0].ID)
	if p.Status != store.StatusExpired {
		t.Fatalf("want expired, got %s", p.Status)
	}
	// Publish the expired one now from the admin page.
	if ok, err := b.Store.PublishNow(ctx, p.ID); !ok || err != nil {
		t.Fatalf("publish now: %v %v", ok, err)
	}
	b.Tick(ctx)
	if len(li.posts) != 1 {
		t.Fatalf("publish now did not post: %d", len(li.posts))
	}
	// Rewrite keeps the slot and project.
	now = time.Date(2026, 12, 2, 10, 50, 0, 0, loc)
	b.Tick(ctx) // drafts the 12:35 news
	q, _ = b.Store.ListQueue(ctx)
	if len(q) != 1 || q[0].Kind != store.KindNews {
		t.Fatalf("want news draft, got %+v", q)
	}
	// The only story is now seen: the rewrite has nothing new to say, so it fails and keeps the draft.
	if err := b.Regenerate(ctx, q[0].ID); err == nil || !strings.Contains(err.Error(), "nothing new to write") {
		t.Fatalf("want 'nothing new to write', got %v", err)
	}
	if kept, err := b.Store.GetPost(ctx, q[0].ID); err != nil || kept.Status != store.StatusDraft {
		t.Fatalf("draft should be kept: %+v %v", kept, err)
	}
}

func TestPublishFailures(t *testing.T) {
	ctx := context.Background()
	loc, _ := time.LoadLocation("Asia/Colombo")
	now := time.Date(2026, 12, 2, 8, 0, 0, 0, loc)
	b, li, nt := newTestBot(t, config.ModeAuto, &now)

	// Not connected: post waits and an alert goes out, no attempts burned.
	b.Tick(ctx)
	now = now.Add(45 * time.Minute)
	b.Tick(ctx)
	q, _ := b.Store.ListQueue(ctx)
	if len(q) != 1 || q[0].Attempts != 0 || q[0].Status != store.StatusApproved {
		t.Fatalf("want waiting approved post, got %+v", q)
	}
	if !contains(nt.subjects, "reconnect LinkedIn") {
		t.Fatalf("missing reconnect alert: %v", nt.subjects)
	}

	// Connected but LinkedIn rejects the post (422): final failure + alert.
	connect(t, b, now.Add(3*24*time.Hour)) // also near expiry
	li.fail = &linkedin.APIError{Status: 422, Body: "bad"}
	b.Tick(ctx)
	p, _ := b.Store.GetPost(ctx, q[0].ID)
	if p.Status != store.StatusFailed || !strings.Contains(p.Note, "422") {
		t.Fatalf("want failed, got %s %q", p.Status, p.Note)
	}
	if !contains(nt.subjects, "failed") || !contains(nt.subjects, "expires in") {
		t.Fatalf("alerts: %v", nt.subjects)
	}

	// Rate limited: stays approved and retries after backoff, up to 3 attempts.
	li.fail = &linkedin.APIError{Status: 429, Body: "slow"}
	if ok, _ := b.Store.PublishNow(ctx, p.ID); !ok {
		t.Fatal("publish now")
	}
	for i := 0; i < 5; i++ {
		b.Tick(ctx)
		now = now.Add(6 * time.Minute)
	}
	p, _ = b.Store.GetPost(ctx, p.ID)
	if p.Status != store.StatusFailed || p.Attempts != 3 {
		t.Fatalf("want failed after 3 attempts, got %s/%d", p.Status, p.Attempts)
	}
	li.fail = nil
	_ = errors.New
}

func contains(xs []string, sub string) bool {
	for _, x := range xs {
		if strings.Contains(x, sub) {
			return true
		}
	}
	return false
}

var _ notify.Notifier = (*captureNotify)(nil)
