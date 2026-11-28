// Package bot plans, drafts and publishes the scheduled LinkedIn posts.
package bot

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/malinanu/linkedin-bot/internal/config"
	"github.com/malinanu/linkedin-bot/internal/content"
	"github.com/malinanu/linkedin-bot/internal/linkedin"
	"github.com/malinanu/linkedin-bot/internal/notify"
	"github.com/malinanu/linkedin-bot/internal/store"
)

const maxAttempts = 3

// LinkedIn is the part of the LinkedIn client the bot uses.
type LinkedIn interface {
	UploadImage(ctx context.Context, token, ownerURN string, data []byte) (string, error)
	CreatePost(ctx context.Context, token, authorURN, commentary string, c *linkedin.Content) (string, error)
}

type Writer interface {
	ProjectPost(ctx context.Context, p content.Project) (*content.Draft, error)
	NewsPost(ctx context.Context, items []content.NewsItem) (*content.Draft, error)
	Poll(ctx context.Context, headlines, recent []string) (*content.Draft, error)
	PromoPost(ctx context.Context, p content.PromoProduct, a content.PromoAngle) (*content.Draft, error)
}

type NewsFetcher func(ctx context.Context) ([]content.NewsItem, []error)

type Bot struct {
	Cfg      *config.Config
	Store    *store.Store
	LinkedIn LinkedIn
	Writer   Writer
	News     NewsFetcher
	Notify   notify.Notifier
	Log      *slog.Logger
	Projects []content.Project
	Promo    *content.Promo // nil = no promo series
	Now      func() time.Time

	tick    sync.Mutex
	mu      sync.Mutex
	backoff map[string]time.Time // slot key -> earliest next generation attempt
}

type Slot struct {
	Kind      store.Kind
	At        time.Time
	ProjectID string // manual project posts only: write about this project instead of the next in rotation
	Angle     string // manual promo posts only: write from this angle instead of the next in rotation
}

func (s Slot) key() string { return string(s.Kind) + "@" + s.At.UTC().Format(time.RFC3339) }

// Slots lists the posting slots that fall in (from, to], in the configured time zone.
func Slots(cfg *config.Config, from, to time.Time) []Slot {
	var out []Slot
	loc := cfg.Location
	day := time.Date(from.In(loc).Year(), from.In(loc).Month(), from.In(loc).Day(), 0, 0, 0, 0, loc)
	for ; !day.After(to); day = day.AddDate(0, 0, 1) {
		add := func(kind store.Kind, clocks []config.Clock) {
			for _, c := range clocks {
				at := time.Date(day.Year(), day.Month(), day.Day(), c.Hour, c.Minute, 0, 0, loc)
				if at.After(from) && !at.After(to) {
					out = append(out, Slot{Kind: kind, At: at})
				}
			}
		}
		add(store.KindProject, cfg.ProjectTimes)
		add(store.KindNews, cfg.NewsTimes)
		if cfg.PollDays[day.Weekday()] {
			add(store.KindPoll, cfg.PollTimes)
		}
		if cfg.PromoDays[day.Weekday()] {
			add(store.KindPromo, cfg.PromoTimes)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].At.Before(out[j].At) })
	return out
}

// Run ticks every minute until ctx ends.
func (b *Bot) Run(ctx context.Context) {
	b.Tick(ctx)
	t := time.NewTicker(time.Minute)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			b.Tick(ctx)
		}
	}
}

// Tick drafts upcoming slots, expires stale drafts, publishes due posts and checks the token.
func (b *Bot) Tick(ctx context.Context) {
	if !b.tick.TryLock() {
		return
	}
	defer b.tick.Unlock()
	now := b.Now()

	for _, s := range Slots(b.Cfg, now, now.Add(b.Cfg.DraftLead)) {
		if err := b.planSlot(ctx, s); err != nil {
			b.Log.Error("draft failed", "kind", s.Kind, "at", s.At, "err", err)
		}
	}
	if n, err := b.Store.ExpireStaleDrafts(ctx, now.Add(-b.Cfg.ReviewGrace)); err != nil {
		b.Log.Error("expire drafts", "err", err)
	} else if n > 0 {
		b.Log.Info("expired unapproved drafts", "count", n)
	}
	b.publishDue(ctx, now)
	b.checkToken(ctx, now)
}

func (b *Bot) planSlot(ctx context.Context, s Slot) error {
	taken, err := b.Store.SlotTaken(ctx, s.Kind, s.At)
	if err != nil || taken {
		return err
	}
	b.mu.Lock()
	if b.backoff == nil {
		b.backoff = map[string]time.Time{}
	}
	if until, ok := b.backoff[s.key()]; ok && b.Now().Before(until) {
		b.mu.Unlock()
		return nil
	}
	b.mu.Unlock()

	p, err := b.Draft(ctx, s)
	if err != nil {
		b.mu.Lock()
		b.backoff[s.key()] = b.Now().Add(10 * time.Minute)
		b.mu.Unlock()
		return err
	}
	inserted, err := b.Store.InsertPost(ctx, p)
	if err != nil || !inserted {
		return err
	}
	b.Log.Info("drafted", "id", p.ID, "kind", p.Kind, "status", p.Status, "at", p.ScheduledAt)
	if p.Status == store.StatusDraft {
		b.Notify.Notify(ctx, fmt.Sprintf("%s post ready for review (%s)", p.Kind, b.localTime(p.ScheduledAt)),
			fmt.Sprintf("A %s post is scheduled for %s and needs your approval.\n\n%s\n\nReview it: %s/\n\nIf it isn't approved within %s of that time, it is skipped.",
				p.Kind, b.localTime(p.ScheduledAt), preview(p), b.Cfg.BaseURL, b.Cfg.ReviewGrace))
	}
	return nil
}

// Draft writes the post for a slot. Slots with nothing to post get a skipped row so they are not retried.
func (b *Bot) Draft(ctx context.Context, s Slot) (*store.Post, error) {
	p := &store.Post{Kind: s.Kind, ScheduledAt: s.At, Status: store.StatusDraft}
	if b.Cfg.Mode == config.ModeAuto {
		p.Status = store.StatusApproved
	}
	switch s.Kind {
	case store.KindProject:
		var proj *content.Project
		var err error
		if s.ProjectID != "" {
			proj, err = b.previewProject(ctx, s.ProjectID)
		} else {
			proj, err = b.nextProject(ctx)
		}
		if err != nil {
			return nil, err
		}
		if proj == nil {
			p.Status, p.Note = store.StatusSkipped, "all projects posted (set REPEAT_PROJECTS=true to cycle again)"
			return p, nil
		}
		if proj.Image != "" {
			if _, err := os.Stat(filepath.Join(b.Cfg.ImagesDir, proj.Image)); err != nil {
				return nil, fmt.Errorf("project %s image: %w", proj.ID, err)
			}
		}
		d, err := b.Writer.ProjectPost(ctx, *proj)
		if err != nil {
			return nil, err
		}
		p.Body, p.Hashtags, p.ProjectID = d.Text, d.Hashtags, proj.ID
		p.ImageFile, p.ImageAlt, p.ArticleURL = proj.Image, firstNonEmpty(proj.ImageAlt, proj.Name+": "+proj.Tagline), proj.Link

	case store.KindNews:
		items, errs := b.News(ctx)
		for _, e := range errs {
			b.Log.Warn("news feed error", "err", e)
		}
		fresh, err := b.unseen(ctx, items, 10)
		if err != nil {
			return nil, err
		}
		if len(fresh) == 0 {
			p.Status, p.Note = store.StatusSkipped, "no new stories in the feeds"
			return p, nil
		}
		d, err := b.Writer.NewsPost(ctx, fresh)
		if errors.Is(err, content.ErrNothingSuitable) {
			p.Status, p.Note = store.StatusSkipped, "no suitable story today"
			return p, nil
		}
		if err != nil {
			return nil, err
		}
		item := fresh[d.Choice]
		if err := b.Store.MarkNewsSeen(ctx, item.URL); err != nil {
			return nil, err
		}
		p.Body, p.Hashtags = d.Text, d.Hashtags
		p.ArticleURL, p.ArticleTitle, p.ArticleDesc = item.URL, d.ArticleTitle, d.ArticleDesc
		p.Note = "source: " + item.Source

	case store.KindPoll:
		items, _ := b.News(ctx)
		var heads []string
		for i, it := range items {
			if i == 8 {
				break
			}
			heads = append(heads, it.Title)
		}
		recent, err := b.Store.RecentPollQuestions(ctx, 12)
		if err != nil {
			return nil, err
		}
		d, err := b.Writer.Poll(ctx, heads, recent)
		if err != nil {
			return nil, err
		}
		p.Body, p.Hashtags = d.Text, d.Hashtags
		p.PollQuestion, p.PollOptions, p.PollDuration = d.Question, d.Options, b.Cfg.PollDuration

	case store.KindPromo:
		if b.Promo == nil {
			p.Status, p.Note = store.StatusSkipped, "promo series is off (no promo.json)"
			return p, nil
		}
		a, err := b.promoAngle(ctx, s.Angle)
		if err != nil {
			return nil, err
		}
		if err := b.checkImage(b.Promo.Product.Image); err != nil {
			return nil, err
		}
		d, err := b.Writer.PromoPost(ctx, b.Promo.Product, *a)
		if err != nil {
			return nil, err
		}
		p.Body, p.Hashtags = d.Text, d.Hashtags
		b.applyPromo(p, a)
	}
	return p, nil
}

// promoAngle returns the named angle, or the least recently used one (never-used first, in file order).
func (b *Bot) promoAngle(ctx context.Context, id string) (*content.PromoAngle, error) {
	if b.Promo == nil {
		return nil, errors.New("promo posts are off: no promo.json")
	}
	if id != "" {
		a, ok := b.Promo.Angle(id)
		if !ok {
			return nil, fmt.Errorf("no promo angle with id %q", id)
		}
		return a, nil
	}
	last := map[string]time.Time{}
	if b.Store != nil {
		var err error
		if last, err = b.Store.PromoAngleLastUsed(ctx); err != nil {
			return nil, err
		}
	}
	pick := &b.Promo.Angles[0]
	for i := range b.Promo.Angles {
		if a := &b.Promo.Angles[i]; last[a.ID].Before(last[pick.ID]) {
			pick = a
		}
	}
	return pick, nil
}

func (b *Bot) applyPromo(p *store.Post, a *content.PromoAngle) {
	pr := b.Promo.Product
	p.PromoAngle, p.ImageFile, p.ArticleURL = a.ID, pr.Image, pr.Link
	p.ImageAlt = firstNonEmpty(pr.ImageAlt, pr.Name+": "+pr.Tagline)
}

func (b *Bot) checkImage(name string) error {
	if name == "" {
		return nil
	}
	if _, err := os.Stat(filepath.Join(b.Cfg.ImagesDir, name)); err != nil {
		return fmt.Errorf("image %s: %w", name, err)
	}
	return nil
}

func (b *Bot) nextProject(ctx context.Context) (*content.Project, error) {
	used, err := b.Store.UsedProjectIDs(ctx)
	if err != nil {
		return nil, err
	}
	for i := range b.Projects {
		if p := &b.Projects[i]; p.IsEnabled() && !used[p.ID] {
			return p, nil
		}
	}
	if !b.Cfg.RepeatProjects {
		return nil, nil
	}
	queued, err := b.Store.QueuedProjectIDs(ctx)
	if err != nil {
		return nil, err
	}
	last, err := b.Store.ProjectLastPublished(ctx)
	if err != nil {
		return nil, err
	}
	var pick *content.Project
	for i := range b.Projects {
		p := &b.Projects[i]
		if !p.IsEnabled() || queued[p.ID] {
			continue
		}
		if pick == nil || last[p.ID].Before(last[pick.ID]) {
			pick = p
		}
	}
	return pick, nil
}

func (b *Bot) unseen(ctx context.Context, items []content.NewsItem, limit int) ([]content.NewsItem, error) {
	if len(items) == 0 {
		return nil, nil
	}
	urls := make([]string, len(items))
	for i, it := range items {
		urls[i] = it.URL
	}
	seen, err := b.Store.SeenNews(ctx, urls)
	if err != nil {
		return nil, err
	}
	var out []content.NewsItem
	dup := map[string]bool{}
	for _, it := range items {
		key := strings.ToLower(it.Title)
		if seen[it.URL] || dup[key] {
			continue
		}
		dup[key] = true
		out = append(out, it)
		if len(out) == limit {
			break
		}
	}
	return out, nil
}

// Regenerate throws away an unpublished draft and writes a new one for the same slot.
func (b *Bot) Regenerate(ctx context.Context, id int64) error {
	b.tick.Lock()
	defer b.tick.Unlock()
	old, err := b.Store.GetPost(ctx, id)
	if err != nil {
		return err
	}
	if old.Status != store.StatusDraft && old.Status != store.StatusApproved && old.Status != store.StatusExpired && old.Status != store.StatusFailed {
		return fmt.Errorf("post %d is %s and cannot be rewritten", id, old.Status)
	}
	// Write the replacement first, so a model error (busy, quota) never loses the existing draft.
	// Project posts are rewritten about the same project.
	slot := Slot{Kind: old.Kind, At: old.ScheduledAt, ProjectID: old.ProjectID, Angle: old.PromoAngle}
	p, err := b.Draft(ctx, slot)
	if err != nil {
		return err
	}
	if p.Status == store.StatusSkipped {
		return fmt.Errorf("nothing new to write: %s", p.Note)
	}
	if err := b.Store.DeletePost(ctx, id); err != nil {
		return err
	}
	p.Manual = old.Manual
	_, err = b.Store.InsertPost(ctx, p)
	return err
}

func (b *Bot) publishDue(ctx context.Context, now time.Time) {
	due, err := b.Store.DuePosts(ctx, now, maxAttempts)
	if err != nil {
		b.Log.Error("load due posts", "err", err)
		return
	}
	if len(due) == 0 {
		return
	}
	acct, err := b.Store.GetAccount(ctx)
	if b.Cfg.DryRun && err != nil {
		acct, err = &store.Account{PersonURN: "urn:li:person:dry-run", ExpiresAt: now.Add(time.Hour)}, nil
	}
	if err != nil || acct.ExpiresAt.Before(now) {
		if ok, _ := b.Store.AlertDue(ctx, "cannot-publish", 6*time.Hour); ok {
			b.Notify.Notify(ctx, "Posts are waiting: reconnect LinkedIn",
				fmt.Sprintf("%d post(s) are due but LinkedIn is not connected or the token has expired.\n\nReconnect: %s/connect", len(due), b.Cfg.BaseURL))
		}
		return
	}
	for _, p := range due {
		urn, err := b.publish(ctx, acct, p)
		if err == nil {
			if err := b.Store.MarkPublished(ctx, p.ID, urn); err != nil {
				b.Log.Error("mark published", "id", p.ID, "err", err)
			}
			b.Log.Info("published", "id", p.ID, "kind", p.Kind, "urn", urn)
			continue
		}
		final := !linkedin.Retryable(err) || p.Attempts+1 >= maxAttempts
		if linkedin.IsAuthError(err) {
			final = false
		}
		b.Log.Error("publish failed", "id", p.ID, "kind", p.Kind, "attempt", p.Attempts+1, "final", final, "err", err)
		_ = b.Store.MarkAttemptFailed(ctx, p.ID, err.Error(), final)
		if final || linkedin.IsAuthError(err) {
			b.Notify.Notify(ctx, fmt.Sprintf("Publishing a %s post failed", p.Kind),
				fmt.Sprintf("Post #%d (%s) could not be published:\n\n%v\n\nOpen %s/ to retry or edit it.", p.ID, b.localTime(p.ScheduledAt), err, b.Cfg.BaseURL))
		}
	}
}

// Commentary renders a post's final text in LinkedIn's Little Text Format.
func Commentary(p *store.Post) string {
	out := linkedin.EscapeText(strings.TrimSpace(p.Body))
	if label := linkLabel(p); label != "" {
		link := p.ArticleURL
		if strings.ContainsAny(link, `\|{}@[]()<>#*_~`) {
			link = linkedin.EscapeText(link)
		}
		out += "\n\n" + label + " " + link
	}
	if tags := linkedin.RenderHashtags(p.Hashtags); tags != "" {
		out += "\n\n" + tags
	}
	return out
}

// linkLabel is the line added before the link of project ("Live:") and promo ("Try it:") posts.
func linkLabel(p *store.Post) string {
	if p.ArticleURL == "" {
		return ""
	}
	switch p.Kind {
	case store.KindProject:
		return "Live:"
	case store.KindPromo:
		return "Try it:"
	}
	return ""
}

func (b *Bot) publish(ctx context.Context, acct *store.Account, p *store.Post) (string, error) {
	commentary := Commentary(p)
	if n := utf8.RuneCountInString(commentary); n > linkedin.MaxCommentary {
		return "", fmt.Errorf("post text is %d characters, LinkedIn allows %d", n, linkedin.MaxCommentary)
	}
	if b.Cfg.DryRun {
		b.Log.Info("DRY RUN: would publish", "id", p.ID, "kind", p.Kind, "commentary", commentary)
		return "dry-run", nil
	}
	var c *linkedin.Content
	switch p.Kind {
	case store.KindProject, store.KindPromo:
		if p.ImageFile != "" {
			data, err := os.ReadFile(filepath.Join(b.Cfg.ImagesDir, p.ImageFile))
			if err != nil {
				return "", err
			}
			imgURN, err := b.LinkedIn.UploadImage(ctx, acct.AccessToken, acct.PersonURN, data)
			if err != nil {
				return "", err
			}
			c = &linkedin.Content{Media: &linkedin.Media{ID: imgURN, AltText: truncateRunes(p.ImageAlt, 300)}}
		}
	case store.KindNews:
		if p.ArticleURL == "" { // hand-written news without a link: plain text post
			break
		}
		if _, err := url.ParseRequestURI(p.ArticleURL); err != nil {
			return "", fmt.Errorf("bad article URL %q", p.ArticleURL)
		}
		c = &linkedin.Content{Article: &linkedin.Article{Source: p.ArticleURL, Title: p.ArticleTitle, Description: p.ArticleDesc}}
	case store.KindPoll:
		if err := content.ValidatePoll(p.PollQuestion, p.PollOptions); err != nil {
			return "", err
		}
		opts := make([]linkedin.PollOption, len(p.PollOptions))
		for i, o := range p.PollOptions {
			opts[i] = linkedin.PollOption{Text: o}
		}
		c = &linkedin.Content{Poll: &linkedin.Poll{Question: p.PollQuestion, Options: opts, Settings: linkedin.PollSettings{Duration: p.PollDuration}}}
	}
	return b.LinkedIn.CreatePost(ctx, acct.AccessToken, acct.PersonURN, commentary, c)
}

func (b *Bot) checkToken(ctx context.Context, now time.Time) {
	acct, err := b.Store.GetAccount(ctx)
	if errors.Is(err, store.ErrNoAccount) {
		if ok, _ := b.Store.AlertDue(ctx, "not-connected", 24*time.Hour); ok {
			b.Notify.Notify(ctx, "Connect your LinkedIn account", "The bot is running but not connected to LinkedIn yet.\n\nConnect: "+b.Cfg.BaseURL+"/connect")
		}
		return
	}
	if err != nil {
		b.Log.Error("load account", "err", err)
		return
	}
	left := acct.ExpiresAt.Sub(now)
	if left < 7*24*time.Hour {
		if ok, _ := b.Store.AlertDue(ctx, "token-expiring", 24*time.Hour); ok {
			b.Notify.Notify(ctx, fmt.Sprintf("LinkedIn connection expires in %d day(s)", int(left.Hours()/24)),
				"LinkedIn tokens for personal apps last 60 days and cannot be renewed automatically.\n\nReconnect (takes 10 seconds): "+b.Cfg.BaseURL+"/connect")
		}
	}
}

func (b *Bot) localTime(t time.Time) string { return t.In(b.Cfg.Location).Format("Mon 2 Jan 15:04") }

func preview(p *store.Post) string {
	s := p.Body
	if p.Kind == store.KindPoll {
		s += "\n\nPoll: " + p.PollQuestion + "\n- " + strings.Join(p.PollOptions, "\n- ")
	}
	return s
}

func truncateRunes(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n])
	}
	return s
}

func firstNonEmpty(xs ...string) string {
	for _, x := range xs {
		if strings.TrimSpace(x) != "" {
			return x
		}
	}
	return ""
}
