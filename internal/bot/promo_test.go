package bot

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/malinanu/linkedin-bot/internal/config"
	"github.com/malinanu/linkedin-bot/internal/content"
	"github.com/malinanu/linkedin-bot/internal/store"
)

func (f *fakeWriter) PromoPost(_ context.Context, p content.PromoProduct, a content.PromoAngle) (*content.Draft, error) {
	f.calls++
	return &content.Draft{Text: p.Name + " for " + a.Audience, Hashtags: []string{"Marketing"}}, nil
}

func testPromo() *content.Promo {
	return &content.Promo{
		Product: content.PromoProduct{Name: "Trunc", Link: "https://trunc.site", Image: "a.jpg", Facts: []string{"short links"}},
		Angles: []content.PromoAngle{
			{ID: "utm", Audience: "marketers", Angle: "campaigns"},
			{ID: "qr", Audience: "small businesses", Angle: "menus"},
		},
	}
}

func TestPromoSlots(t *testing.T) {
	cfg := testCfg(t, config.ModeAuto)
	cfg.PromoTimes = []config.Clock{{Hour: 10, Minute: 15}}
	cfg.PromoDays = map[time.Weekday]bool{time.Wednesday: true, time.Saturday: true}
	tue := time.Date(2026, 12, 1, 0, 0, 0, 0, cfg.Location)
	var got []string
	for _, s := range Slots(cfg, tue, tue.AddDate(0, 0, 7)) {
		if s.Kind == store.KindPromo {
			got = append(got, s.At.In(cfg.Location).Format("Mon 15:04"))
		}
	}
	if strings.Join(got, ",") != "Wed 10:15,Sat 10:15" {
		t.Fatalf("promo slots %v", got)
	}
}

func TestPromoCommentary(t *testing.T) {
	p := &store.Post{Kind: store.KindPromo, Body: "Short links (with data)", ArticleURL: "https://trunc.site", Hashtags: []string{"Marketing"}}
	c := Commentary(p)
	if !strings.Contains(c, `Short links \(with data\)`) || !strings.Contains(c, "\n\nTry it: https://trunc.site") {
		t.Fatalf("commentary %q", c)
	}
	if pt := PlainText(p); !strings.Contains(pt, "Try it: https://trunc.site") || strings.Contains(pt, "Live:") {
		t.Fatalf("plain text %q", pt)
	}
}

func TestPromoAngleRotation(t *testing.T) {
	ctx := context.Background()
	loc, _ := time.LoadLocation("Asia/Colombo")
	now := time.Date(2026, 12, 2, 6, 0, 0, 0, loc) // Wednesday
	b, li, _ := newTestBot(t, config.ModeAuto, &now)
	b.Promo = testPromo()
	b.Cfg.PromoTimes = []config.Clock{{Hour: 8, Minute: 0}}
	b.Cfg.PromoDays = map[time.Weekday]bool{time.Wednesday: true, time.Thursday: true, time.Friday: true}
	connect(t, b, now.AddDate(0, 1, 0))

	var angles []string
	for day := 0; day < 3; day++ {
		b.Tick(ctx) // drafts today's 08:00 promo (within the 3h lead)
		now = now.Add(3 * time.Hour)
		b.Tick(ctx) // publishes it
		now = now.Add(21 * time.Hour)
	}
	hist, _ := b.Store.ListHistory(ctx, 10)
	for i := len(hist) - 1; i >= 0; i-- {
		if p := hist[i]; p.Kind == store.KindPromo {
			if p.Status != store.StatusPublished || p.ImageFile != "a.jpg" || p.ArticleURL != "https://trunc.site" {
				t.Fatalf("promo post %+v", p)
			}
			angles = append(angles, p.PromoAngle)
		}
	}
	if strings.Join(angles, ",") != "utm,qr,utm" {
		t.Fatalf("angle rotation %v, want utm,qr,utm", angles)
	}
	if !contains(li.posts, "Try it: https://trunc.site") {
		t.Fatalf("published text lacks the link line: %q", li.posts)
	}

	// A hand-added promo can pick its angle; a rewrite keeps it.
	p, err := b.AddManual(ctx, store.KindPromo, "qr", now.Add(time.Hour), false)
	if err != nil {
		t.Fatal(err)
	}
	if p.PromoAngle != "qr" || !p.Manual {
		t.Fatalf("manual promo %+v", p)
	}
	if err := b.Regenerate(ctx, p.ID); err != nil {
		t.Fatal(err)
	}
	q, _ := b.Store.ListQueue(ctx)
	if len(q) != 1 || q[0].PromoAngle != "qr" || !q[0].Manual {
		t.Fatalf("rewritten promo %+v", q)
	}
	// Rescheduling copies the angle.
	newID, err := b.Store.Reschedule(ctx, q[0].ID, now.Add(5*time.Hour), false, "later")
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := b.Store.GetPost(ctx, newID); got.PromoAngle != "qr" {
		t.Fatalf("rescheduled promo lost its angle: %+v", got)
	}
	if _, err := b.AddManual(ctx, store.KindPromo, "nope", now.Add(time.Hour), false); err == nil {
		t.Fatal("unknown angle accepted")
	}
}

func TestPromoOffWithoutFile(t *testing.T) {
	ctx := context.Background()
	loc, _ := time.LoadLocation("Asia/Colombo")
	now := time.Date(2026, 12, 2, 6, 0, 0, 0, loc)
	b, _, _ := newTestBot(t, config.ModeAuto, &now)
	p, err := b.Draft(ctx, Slot{Kind: store.KindPromo, At: now.Add(time.Hour)})
	if err != nil || p.Status != store.StatusSkipped {
		t.Fatalf("no promo.json: want a skipped row, got %+v, %v", p, err)
	}
	if err := b.AddFromPreview(ctx, &store.Post{Kind: store.KindPromo, ScheduledAt: now.Add(time.Hour), Body: "x", PromoAngle: "utm"}, false); err == nil {
		t.Fatal("promo from preview accepted with the series off")
	}
}

func writeImages(t *testing.T, dir string, names ...string) {
	t.Helper()
	for _, n := range names {
		if err := os.WriteFile(filepath.Join(dir, n), []byte("img"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func TestEachPostGetsItsOwnImage(t *testing.T) {
	ctx := context.Background()
	loc, _ := time.LoadLocation("Asia/Colombo")
	now := time.Date(2026, 12, 2, 6, 0, 0, 0, loc)
	b, _, _ := newTestBot(t, config.ModeReview, &now)
	writeImages(t, b.Cfg.ImagesDir, "utm1.jpg", "utm2.jpg", "qr.jpg", "a2.jpg")
	b.Promo = testPromo()
	b.Promo.Angles[0].Images = []string{"utm1.jpg", "utm2.jpg"}
	b.Promo.Angles[1].Images = []string{"qr.jpg"}

	var got []string
	for i, angle := range []string{"utm", "qr", "utm", "utm"} {
		p, err := b.AddManual(ctx, store.KindPromo, angle, now.Add(time.Duration(i+1)*time.Hour), false)
		if err != nil {
			t.Fatal(err)
		}
		got = append(got, p.ImageFile)
	}
	// Different angles: different covers. Same angle: never-used first, then least recently used.
	if strings.Join(got, ",") != "utm1.jpg,qr.jpg,utm2.jpg,utm1.jpg" {
		t.Fatalf("promo images %v", got)
	}

	// A project with extra covers: a second post about it uses the next one.
	b.Projects[0].Images = []string{"a2.jpg"}
	var proj []string
	for i := 0; i < 2; i++ {
		p, err := b.AddManual(ctx, store.KindProject, "a", now.Add(time.Duration(10+i)*time.Hour), false)
		if err != nil {
			t.Fatal(err)
		}
		proj = append(proj, p.ImageFile)
	}
	if strings.Join(proj, ",") != "a.jpg,a2.jpg" {
		t.Fatalf("project images %v", proj)
	}

	// Add to queue from a preview keeps the shown image only if it belongs to that angle.
	keep := &store.Post{Kind: store.KindPromo, ScheduledAt: now.Add(20 * time.Hour), Body: "x", PromoAngle: "utm", ImageFile: "utm2.jpg"}
	if err := b.AddFromPreview(ctx, keep, false); err != nil || keep.ImageFile != "utm2.jpg" {
		t.Fatalf("preview image not kept: %q %v", keep.ImageFile, err)
	}
	other := &store.Post{Kind: store.KindPromo, ScheduledAt: now.Add(21 * time.Hour), Body: "x", PromoAngle: "utm", ImageFile: "qr.jpg"}
	if err := b.AddFromPreview(ctx, other, false); err != nil || other.ImageFile == "qr.jpg" {
		t.Fatalf("image from another angle accepted: %q %v", other.ImageFile, err)
	}
}
