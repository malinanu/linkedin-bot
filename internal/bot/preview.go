package bot

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/malinanu/linkedin-bot/internal/content"
	"github.com/malinanu/linkedin-bot/internal/linkedin"
	"github.com/malinanu/linkedin-bot/internal/store"
)

// Preview writes a post the way the scheduler would, but saves nothing and posts nothing.
// Store may be nil (the CLI preview runs without a database). id is a project ID for project
// posts or an angle ID for promo posts; empty means the next in rotation.
func (b *Bot) Preview(ctx context.Context, kind store.Kind, id string) (*store.Post, error) {
	projectID := id
	p := &store.Post{Kind: kind, Status: store.StatusDraft, ScheduledAt: b.Now()}
	switch kind {
	case store.KindProject:
		proj, err := b.previewProject(ctx, projectID)
		if err != nil {
			return nil, err
		}
		if err := b.applyProject(ctx, p, proj, ""); err != nil {
			return nil, err
		}
		d, err := b.Writer.ProjectPost(ctx, *proj)
		if err != nil {
			return nil, err
		}
		p.Body, p.Hashtags = d.Text, d.Hashtags

	case store.KindNews:
		items, _ := b.News(ctx)
		if b.Store != nil {
			fresh, err := b.unseen(ctx, items, 10)
			if err != nil {
				return nil, err
			}
			items = fresh
		} else if len(items) > 10 {
			items = items[:10]
		}
		if len(items) == 0 {
			return nil, errors.New("no recent stories in the feeds")
		}
		d, err := b.Writer.NewsPost(ctx, items)
		if err != nil {
			return nil, err
		}
		it := items[d.Choice]
		p.Body, p.Hashtags = d.Text, d.Hashtags
		p.ArticleURL, p.ArticleTitle, p.ArticleDesc, p.Note = it.URL, d.ArticleTitle, d.ArticleDesc, "source: "+it.Source

	case store.KindPoll:
		items, _ := b.News(ctx)
		var heads []string
		for i, it := range items {
			if i == 8 {
				break
			}
			heads = append(heads, it.Title)
		}
		var recent []string
		if b.Store != nil {
			var err error
			if recent, err = b.Store.RecentPollQuestions(ctx, 12); err != nil {
				return nil, err
			}
		}
		d, err := b.Writer.Poll(ctx, heads, recent)
		if err != nil {
			return nil, err
		}
		p.Body, p.Hashtags = d.Text, d.Hashtags
		p.PollQuestion, p.PollOptions, p.PollDuration = d.Question, d.Options, b.Cfg.PollDuration

	case store.KindPromo:
		a, err := b.promoAngle(ctx, id)
		if err != nil {
			return nil, err
		}
		if err := b.applyPromo(ctx, p, a, ""); err != nil {
			return nil, err
		}
		d, err := b.Writer.PromoPost(ctx, b.Promo.Product, *a)
		if err != nil {
			return nil, err
		}
		p.Body, p.Hashtags = d.Text, d.Hashtags
	default:
		return nil, fmt.Errorf("unknown post type %q (use project, news, poll or promo)", kind)
	}
	return p, nil
}

func (b *Bot) previewProject(ctx context.Context, id string) (*content.Project, error) {
	if id != "" {
		for i := range b.Projects {
			if b.Projects[i].ID == id {
				return &b.Projects[i], nil
			}
		}
		return nil, fmt.Errorf("no project with id %q", id)
	}
	if b.Store != nil {
		if p, err := b.nextProject(ctx); err != nil || p != nil {
			return p, err
		}
	}
	for i := range b.Projects {
		if b.Projects[i].IsEnabled() {
			return &b.Projects[i], nil
		}
	}
	return nil, errors.New("no projects enabled")
}

// PlainText shows a post roughly as it will read on LinkedIn (hashtags as #Tag, no escaping).
func PlainText(p *store.Post) string {
	var sb strings.Builder
	sb.WriteString(strings.TrimSpace(p.Body))
	if label := linkLabel(p); label != "" {
		sb.WriteString("\n\n" + label + " " + p.ArticleURL)
	}
	var tags []string
	for _, t := range p.Hashtags {
		if c := linkedin.CleanHashtag(t); c != "" {
			tags = append(tags, "#"+c)
		}
	}
	if len(tags) > 0 {
		sb.WriteString("\n\n" + strings.Join(tags, " "))
	}
	return sb.String()
}
