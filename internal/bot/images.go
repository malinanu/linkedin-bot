package bot

import (
	"context"
	"slices"

	"github.com/malinanu/linkedin-bot/internal/content"
	"github.com/malinanu/linkedin-bot/internal/store"
)

// pickImage chooses the image for a new post: prefer, if it is one of the candidates (a preview's
// image kept as shown); otherwise an image no queued or published post uses yet, in list order;
// otherwise the one whose latest post is oldest. Without a store (CLI preview) it is the first one.
func (b *Bot) pickImage(ctx context.Context, candidates []string, prefer string) (string, error) {
	if len(candidates) == 0 {
		return "", nil
	}
	if prefer != "" && slices.Contains(candidates, prefer) {
		return prefer, nil
	}
	if b.Store == nil || len(candidates) == 1 {
		return candidates[0], nil
	}
	last, err := b.Store.ImageLastUsed(ctx, candidates)
	if err != nil {
		return "", err
	}
	pick := candidates[0]
	for _, c := range candidates {
		if last[c].Before(last[pick]) {
			pick = c
		}
	}
	return pick, nil
}

// applyProject sets a project post's image, alt text and link. prefer keeps a specific image if it
// belongs to the project; anything else is ignored.
func (b *Bot) applyProject(ctx context.Context, p *store.Post, proj *content.Project, prefer string) error {
	img, err := b.pickImage(ctx, proj.AllImages(), prefer)
	if err != nil {
		return err
	}
	if err := b.checkImage(img); err != nil {
		return err
	}
	p.ProjectID, p.ImageFile, p.ArticleURL = proj.ID, img, proj.Link
	p.ImageAlt = firstNonEmpty(proj.ImageAlt, proj.Name+": "+proj.Tagline)
	return nil
}

// applyPromo sets a promo post's angle, image, alt text and link (the product's link).
func (b *Bot) applyPromo(ctx context.Context, p *store.Post, a *content.PromoAngle, prefer string) error {
	pr := b.Promo.Product
	img, err := b.pickImage(ctx, a.AllImages(pr), prefer)
	if err != nil {
		return err
	}
	if err := b.checkImage(img); err != nil {
		return err
	}
	p.PromoAngle, p.ImageFile, p.ArticleURL = a.ID, img, pr.Link
	p.ImageAlt = firstNonEmpty(a.ImageAlt, pr.ImageAlt, pr.Name+": "+pr.Tagline)
	return nil
}
