package bot

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/malinanu/linkedin-bot/internal/config"
	"github.com/malinanu/linkedin-bot/internal/content"
	"github.com/malinanu/linkedin-bot/internal/store"
)

func TestManualPostDoesNotBlockSlot(t *testing.T) {
	ctx := context.Background()
	loc, _ := time.LoadLocation("Asia/Colombo")
	now := time.Date(2026, 12, 1, 6, 0, 0, 0, loc) // Tuesday
	b, _, _ := newTestBot(t, config.ModeReview, &now)

	slot := time.Date(2026, 12, 1, 8, 40, 0, 0, loc)
	p, err := b.AddManual(ctx, store.KindProject, "c", slot, false)
	if err != nil {
		t.Fatal(err)
	}
	if !p.Manual || p.ProjectID != "c" || p.Status != store.StatusDraft {
		t.Fatalf("manual post: %+v", p)
	}
	b.Tick(ctx) // 08:40 slot is within the 3h lead: the regular draft must still be written
	q, _ := b.Store.ListQueue(ctx)
	var regular bool
	for _, x := range q {
		if !x.Manual && x.Kind == store.KindProject && x.ScheduledAt.Equal(slot) {
			regular = true
			if x.ProjectID == "c" {
				t.Fatal("rotation picked the project already queued by hand")
			}
		}
	}
	if !regular {
		t.Fatalf("regular 08:40 slot not drafted next to the manual post: %+v", q)
	}
	if _, err := b.AddManual(ctx, store.KindNews, "", now.Add(-time.Hour), false); err == nil {
		t.Fatal("a time in the past must be refused")
	}
}

func TestRescheduleSkipped(t *testing.T) {
	ctx := context.Background()
	loc, _ := time.LoadLocation("Asia/Colombo")
	now := time.Date(2026, 12, 1, 6, 0, 0, 0, loc)
	b, li, _ := newTestBot(t, config.ModeReview, &now)
	connect(t, b, now.Add(50*24*time.Hour))

	b.Tick(ctx) // drafts the 08:40 project (Alpha)
	q, _ := b.Store.ListQueue(ctx)
	if len(q) != 1 || q[0].ProjectID != "a" {
		t.Fatalf("queue: %+v", q)
	}
	orig := q[0]
	if ok, err := b.Store.SetStatus(ctx, orig.ID, store.StatusSkipped, store.StatusDraft); !ok || err != nil {
		t.Fatal(ok, err)
	}

	at := time.Date(2026, 12, 1, 10, 0, 0, 0, loc)
	newID, err := b.Store.Reschedule(ctx, orig.ID, at, true, "Tue 1 Dec 10:00")
	if err != nil {
		t.Fatal(err)
	}
	cp, _ := b.Store.GetPost(ctx, newID)
	if !cp.Manual || cp.Status != store.StatusApproved || !cp.ScheduledAt.Equal(at) || cp.Body != orig.Body || cp.ImageFile != "a.jpg" {
		t.Fatalf("copy: %+v", cp)
	}
	src, _ := b.Store.GetPost(ctx, orig.ID)
	if src.Status != store.StatusSkipped || !strings.Contains(src.Note, "moved to Tue 1 Dec 10:00 as #") {
		t.Fatalf("source: %+v", src)
	}

	// The old slot stays taken (no re-draft) and Alpha isn't picked again by the rotation.
	b.Tick(ctx)
	q, _ = b.Store.ListQueue(ctx)
	if len(q) != 1 || q[0].ID != newID {
		t.Fatalf("old slot re-drafted or duplicate: %+v", q)
	}
	if p, _ := b.nextProject(ctx); p == nil || p.ID == "a" {
		t.Fatalf("next project should skip Alpha, got %+v", p)
	}

	// Moving a queued manual post happens in place.
	at2 := at.Add(30 * time.Minute)
	id2, err := b.Store.Reschedule(ctx, newID, at2, true, "x")
	if err != nil || id2 != newID {
		t.Fatalf("in-place move: id %d err %v", id2, err)
	}

	// It posts at the new time.
	now = at2.Add(time.Minute)
	b.Tick(ctx)
	if len(li.posts) != 1 || !strings.Contains(li.posts[0], "About Alpha") {
		t.Fatalf("posts: %q", li.posts)
	}
	if _, err := b.Store.Reschedule(ctx, newID, at2.Add(time.Hour), false, "x"); err == nil {
		t.Fatal("a published post must not be reschedulable")
	}
}

func TestBlankDraftNeedsText(t *testing.T) {
	ctx := context.Background()
	loc, _ := time.LoadLocation("Asia/Colombo")
	now := time.Date(2026, 12, 1, 6, 0, 0, 0, loc)
	b, li, _ := newTestBot(t, config.ModeAuto, &now)
	connect(t, b, now.Add(50*24*time.Hour))

	at := now.Add(time.Hour)
	p, err := b.AddBlank(ctx, store.KindNews, "", at)
	if err != nil {
		t.Fatal(err)
	}
	if p.Status != store.StatusDraft { // even in auto mode
		t.Fatalf("blank status %s", p.Status)
	}
	if err := Ready(p); !errors.Is(err, ErrEmptyPost) {
		t.Fatalf("Ready on blank: %v", err)
	}
	poll, _ := b.AddBlank(ctx, store.KindPoll, "", at)
	if poll.PollDuration != "THREE_DAYS" || Ready(poll) == nil {
		t.Fatalf("blank poll: %+v", poll)
	}

	// Filled in by hand without a link: posts as plain text.
	if ok, err := b.Store.UpdateContent(ctx, p.ID, "My own take", nil, "", nil); !ok || err != nil {
		t.Fatal(ok, err)
	}
	if ok, err := b.Store.SetStatus(ctx, p.ID, store.StatusApproved, store.StatusDraft); !ok || err != nil {
		t.Fatal(ok, err)
	}
	now = at.Add(time.Minute)
	b.Tick(ctx)
	got, _ := b.Store.GetPost(ctx, p.ID)
	if got.Status != store.StatusPublished || !contains(li.posts, "My own take") {
		t.Fatalf("text-only news: %+v / %q", got, li.posts)
	}
}

func TestAddFromPreview(t *testing.T) {
	ctx := context.Background()
	loc, _ := time.LoadLocation("Asia/Colombo")
	now := time.Date(2026, 12, 1, 6, 0, 0, 0, loc)
	b, _, _ := newTestBot(t, config.ModeReview, &now)

	at := now.Add(2 * time.Hour)
	// Image file in the form is ignored; it comes from projects.json.
	p := &store.Post{Kind: store.KindProject, ScheduledAt: at, Body: "Hand-picked", ProjectID: "a", ImageFile: "../../etc/passwd"}
	if err := b.AddFromPreview(ctx, p, false); err != nil {
		t.Fatal(err)
	}
	got, _ := b.Store.GetPost(ctx, p.ID)
	if got.ImageFile != "a.jpg" || got.ArticleURL != "https://alpha.example" || !got.Manual || got.Status != store.StatusDraft {
		t.Fatalf("from preview: %+v", got)
	}
	bad := &store.Post{Kind: store.KindPoll, ScheduledAt: at, Body: "x", PollQuestion: "Q?", PollOptions: []string{"only one"}}
	if err := b.AddFromPreview(ctx, bad, false); err == nil {
		t.Fatal("invalid poll accepted")
	}
	news := &store.Post{Kind: store.KindNews, ScheduledAt: at, Body: "n", ArticleURL: "javascript:alert(1)"}
	if err := b.AddFromPreview(ctx, news, false); err == nil {
		t.Fatal("non-http article link accepted")
	}
}

func TestRewriteKeepsDraftOnModelError(t *testing.T) {
	ctx := context.Background()
	loc, _ := time.LoadLocation("Asia/Colombo")
	now := time.Date(2026, 12, 1, 6, 0, 0, 0, loc)
	b, _, _ := newTestBot(t, config.ModeReview, &now)
	b.Tick(ctx)
	q, _ := b.Store.ListQueue(ctx)
	if len(q) != 1 {
		t.Fatalf("queue %+v", q)
	}
	b.Writer = failingWriter{&fakeWriter{}}
	if err := b.Regenerate(ctx, q[0].ID); err == nil {
		t.Fatal("want model error")
	}
	if _, err := b.Store.GetPost(ctx, q[0].ID); err != nil {
		t.Fatalf("draft was lost on a failed rewrite: %v", err)
	}
}

type failingWriter struct{ *fakeWriter }

func (failingWriter) ProjectPost(context.Context, content.Project) (*content.Draft, error) {
	return nil, errors.New("Gemini is busy")
}
