package bot

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/malinanu/linkedin-bot/internal/config"
	"github.com/malinanu/linkedin-bot/internal/content"
	"github.com/malinanu/linkedin-bot/internal/linkedin"
	"github.com/malinanu/linkedin-bot/internal/store"
)

// ErrEmptyPost is returned when someone tries to approve or post a draft that has no text yet.
var ErrEmptyPost = errors.New("write the post text first (and the poll question and options, for a poll)")

// Ready reports whether a post has enough content to be approved or published.
func Ready(p *store.Post) error {
	if strings.TrimSpace(p.Body) == "" {
		return ErrEmptyPost
	}
	if p.Kind == store.KindPoll {
		if err := content.ValidatePoll(p.PollQuestion, p.PollOptions); err != nil {
			return fmt.Errorf("poll isn't ready: %w", err)
		}
	}
	return nil
}

func (b *Bot) checkManualTime(at time.Time) error {
	if at.Before(b.Now().Add(time.Minute)) {
		return errors.New("pick a time at least a minute in the future (use Post now to send it right away)")
	}
	return nil
}

func (b *Bot) manualStatus(approve bool) store.Status {
	if approve || b.Cfg.Mode == config.ModeAuto {
		return store.StatusApproved
	}
	return store.StatusDraft
}

// AddManual has the writer draft a post of the given kind for a time Malin picked and queues it.
// id picks a specific project (project posts) or angle (promo posts); empty = next in rotation.
func (b *Bot) AddManual(ctx context.Context, kind store.Kind, id string, at time.Time, approve bool) (*store.Post, error) {
	if err := b.checkManualTime(at); err != nil {
		return nil, err
	}
	slot := Slot{Kind: kind, At: at}
	switch kind {
	case store.KindProject:
		slot.ProjectID = id
	case store.KindPromo:
		slot.Angle = id
	}
	b.tick.Lock()
	defer b.tick.Unlock()
	p, err := b.Draft(ctx, slot)
	if err != nil {
		return nil, err
	}
	if p.Status == store.StatusSkipped { // nothing to write about: say so instead of queueing an empty row
		return nil, fmt.Errorf("nothing to write: %s", p.Note)
	}
	p.Manual, p.Status = true, b.manualStatus(approve)
	p.Note = strings.TrimSpace(strings.TrimPrefix(p.Note+" · added by hand", " · "))
	if _, err := b.Store.InsertPost(ctx, p); err != nil {
		return nil, err
	}
	return p, nil
}

// AddBlank queues an empty draft to be written by hand. Project and promo posts get their image and link.
// id is a project ID (project posts) or an angle ID (promo posts).
func (b *Bot) AddBlank(ctx context.Context, kind store.Kind, id string, at time.Time) (*store.Post, error) {
	if err := b.checkManualTime(at); err != nil {
		return nil, err
	}
	p := &store.Post{Kind: kind, Status: store.StatusDraft, ScheduledAt: at, Manual: true, Note: "written by hand"}
	switch kind {
	case store.KindProject:
		proj, err := b.previewProject(ctx, id)
		if err != nil {
			return nil, err
		}
		if err := b.applyProject(ctx, p, proj, ""); err != nil {
			return nil, err
		}
	case store.KindPromo:
		a, err := b.promoAngle(ctx, id)
		if err != nil {
			return nil, err
		}
		if err := b.applyPromo(ctx, p, a, ""); err != nil {
			return nil, err
		}
	case store.KindPoll:
		p.PollDuration = b.Cfg.PollDuration
	case store.KindNews:
	default:
		return nil, fmt.Errorf("unknown post type %q", kind)
	}
	if _, err := b.Store.InsertPost(ctx, p); err != nil {
		return nil, err
	}
	return p, nil
}

// AddFromPreview queues a post exactly as the preview page showed it (no second model call).
// Images and links come from projects.json / promo.json. The form's image is kept only if it is one of
// that project's or angle's own images (so the preview's cover stays); anything else is ignored.
func (b *Bot) AddFromPreview(ctx context.Context, p *store.Post, approve bool) error {
	if err := b.checkManualTime(p.ScheduledAt); err != nil {
		return err
	}
	p.Body = strings.TrimSpace(p.Body)
	p.Manual, p.Status, p.Note = true, b.manualStatus(approve), "from preview"
	shown := p.ImageFile
	p.ImageFile, p.ImageAlt = "", ""
	switch p.Kind {
	case store.KindProject:
		proj, err := b.previewProject(ctx, p.ProjectID)
		if err != nil {
			return err
		}
		if err := b.applyProject(ctx, p, proj, shown); err != nil {
			return err
		}
		p.ArticleTitle, p.ArticleDesc, p.PollQuestion, p.PollOptions, p.PromoAngle = "", "", "", nil, ""
	case store.KindPromo:
		// Image and link come from promo.json; an unknown angle is refused.
		if p.PromoAngle == "" {
			return errors.New("promo post has no angle")
		}
		a, err := b.promoAngle(ctx, p.PromoAngle)
		if err != nil {
			return err
		}
		if err := b.applyPromo(ctx, p, a, shown); err != nil {
			return err
		}
		p.ProjectID, p.ArticleTitle, p.ArticleDesc, p.PollQuestion, p.PollOptions = "", "", "", "", nil
	case store.KindNews:
		if p.ArticleURL != "" {
			if u, err := url.ParseRequestURI(p.ArticleURL); err != nil || (u.Scheme != "https" && u.Scheme != "http") {
				return fmt.Errorf("bad article link %q", p.ArticleURL)
			}
		}
		p.ProjectID, p.PollQuestion, p.PollOptions, p.PromoAngle = "", "", nil, ""
	case store.KindPoll:
		p.PollDuration = b.Cfg.PollDuration
		p.ProjectID, p.ArticleURL, p.ArticleTitle, p.ArticleDesc, p.PromoAngle = "", "", "", "", ""
	default:
		return fmt.Errorf("unknown post type %q", p.Kind)
	}
	if err := Ready(p); err != nil {
		return err
	}
	if n := utf8.RuneCountInString(Commentary(p)); n > linkedin.MaxCommentary {
		return fmt.Errorf("post text is %d characters, LinkedIn allows %d", n, linkedin.MaxCommentary)
	}
	if p.Kind == store.KindNews && p.ArticleURL != "" {
		if err := b.Store.MarkNewsSeen(ctx, p.ArticleURL); err != nil {
			return err
		}
	}
	_, err := b.Store.InsertPost(ctx, p)
	return err
}
