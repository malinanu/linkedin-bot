package content

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"
)

// LLM is the part of the Claude client the writer needs.
type LLM interface {
	CompleteJSON(ctx context.Context, system, prompt string, out any, validate func() error) error
}

type Writer struct {
	LLM             LLM
	DefaultHashtags []string
}

const voice = `You write LinkedIn posts in the first person for Malin Jayaweera: a full-stack engineer with 8+ years of experience, based in Colombo, Sri Lanka, who runs his own company 3logiq and ships production SaaS products as a solo developer (Go, Next.js, Flutter, PostgreSQL, Docker on Oracle Cloud).

Voice: direct and practical, an engineer talking to engineers and founders. Plain English, short paragraphs (1-3 sentences), line breaks between them. Bullet lines start with "• ".
Do not use: hype words (revolutionary, game-changer, thrilled, excited to announce, delve, leverage, unlock), clickbait, more than one emoji, em dashes, markdown (no **bold**, no headings), URLs in the text, or hashtags in the text.
Never invent facts, numbers, users, clients, awards or results that are not in the input. If a detail is missing, leave it out.
Reply with one JSON object only, no code fences.`

// Draft is what the writer returns for any post type.
type Draft struct {
	Text         string   `json:"text"`
	Hashtags     []string `json:"hashtags"`
	ArticleTitle string   `json:"article_title,omitempty"`
	ArticleDesc  string   `json:"article_description,omitempty"`
	Choice       int      `json:"choice"`
	Question     string   `json:"question,omitempty"`
	Options      []string `json:"options,omitempty"`
}

// ErrNothingSuitable means no candidate was worth posting.
var ErrNothingSuitable = errors.New("content: nothing suitable to post")

func (w *Writer) ProjectPost(ctx context.Context, p Project) (*Draft, error) {
	facts, _ := json.MarshalIndent(map[string]any{
		"name": p.Name, "tagline": p.Tagline, "status": p.Status, "in_progress": p.Ongoing,
		"built_at": p.AssociatedWith, "has_live_link": p.Link != "", "description": p.Description, "skills": p.Skills,
	}, "", "  ")
	prompt := fmt.Sprintf(`Write a LinkedIn post showcasing this project of mine. An image of it is attached to the post.

Project facts (the only facts you may use):
%s

Requirements:
- 110 to 220 words.
- First line is a short hook about the problem or the idea, not "I'm excited" and not the project name alone.
- Say what it is and who it is for, then 2 to 4 bullet lines on what I built and the stack, taken from the facts.
- If in_progress is true, make clear it is still being built (building in public). If built_at is "Ogilvy", say I built it as part of the Ogilvy digital/innovation team.
- Do not mention or write the link; if has_live_link is true, a "Live:" line with the URL is added after your text automatically.
- Finish with one short question to readers.
- 3 to 5 hashtags (words only, no # sign) relevant to the stack or domain.

JSON shape: {"text": "...", "hashtags": ["..."]}`, facts)

	var d Draft
	err := w.LLM.CompleteJSON(ctx, voice, prompt, &d, func() error {
		return checkDraft(&d, 2600, 3, 6)
	})
	if err != nil {
		return nil, err
	}
	d.Hashtags = w.withDefaults(d.Hashtags)
	return &d, nil
}

// NewsPost picks the best candidate and writes a post about it. Choice is the index into items.
func (w *Writer) NewsPost(ctx context.Context, items []NewsItem) (*Draft, error) {
	if len(items) == 0 {
		return nil, ErrNothingSuitable
	}
	var sb strings.Builder
	for i, it := range items {
		fmt.Fprintf(&sb, "[%d] %s\nSource: %s | Published: %s\nSummary: %s\n\n", i, it.Title, it.Source, it.Published.Format("2006-01-02 15:04 MST"), it.Summary)
	}
	prompt := fmt.Sprintf(`Here are today's tech news candidates (titles and feed summaries only):

%s
Pick the ONE story most useful to software engineers, SaaS founders and tech people in Sri Lanka and the region. Prefer developer tools, AI in software development, cloud, security, open source, programming languages, startups and product launches with technical substance. Skip politics, crime, lawsuits about individuals, celebrity news, pure funding announcements and anything you cannot explain from the summary. If none qualify, reply {"choice": -1}.

Then write the post:
- 90 to 180 words.
- What happened, in my own words, using only what the title and summary say. Do not quote the source, do not copy its sentences, and do not add details that are not in the summary.
- Why it matters for developers or founders, then my short take, framed as my opinion.
- Finish with one question to readers.
- Do not put the URL in the text; the article is attached as a link card.
- article_title: a neutral title for the link card, max 120 characters.
- article_description: one neutral sentence, max 200 characters.
- 3 to 5 hashtags (words only).

JSON shape: {"choice": 0, "text": "...", "hashtags": ["..."], "article_title": "...", "article_description": "..."}`, sb.String())

	var d Draft
	err := w.LLM.CompleteJSON(ctx, voice, prompt, &d, func() error {
		if d.Choice == -1 {
			return nil
		}
		if d.Choice < 0 || d.Choice >= len(items) {
			return fmt.Errorf("choice must be between 0 and %d, or -1", len(items)-1)
		}
		if err := checkDraft(&d, 2000, 3, 6); err != nil {
			return err
		}
		if n := utf8.RuneCountInString(d.ArticleTitle); n == 0 || n > 200 {
			return fmt.Errorf("article_title must be 1-200 characters, got %d", n)
		}
		if utf8.RuneCountInString(d.ArticleDesc) > 250 {
			return errors.New("article_description must be at most 250 characters")
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if d.Choice == -1 {
		return nil, ErrNothingSuitable
	}
	d.Hashtags = w.withDefaults(d.Hashtags)
	return &d, nil
}

// Poll writes a poll on a developer or tech-career topic, avoiding recent questions.
func (w *Writer) Poll(ctx context.Context, headlines []string, recentQuestions []string) (*Draft, error) {
	prompt := fmt.Sprintf(`Write a LinkedIn poll that software engineers and tech founders will want to answer.

Topic ideas from this week's headlines (optional inspiration):
%s
Do NOT repeat or closely rephrase these recent poll questions:
%s
Rules:
- Topic: software engineering practice, developer tools, AI in development, cloud and DevOps, SaaS building, or tech careers.
- Never about politics, religion, health, salaries of individuals, or anything personal or sensitive.
- question: max 140 characters, neutral wording, ends with "?".
- options: 2 to 4 options, each max 30 characters, distinct, no emojis.
- text: 20 to 70 words introducing why I am asking, from my own experience as a solo SaaS builder, no invented facts.
- 2 to 4 hashtags (words only).

JSON shape: {"text": "...", "question": "...", "options": ["...", "..."], "hashtags": ["..."]}`, bullets(headlines, "(none)"), bullets(recentQuestions, "(none)"))

	var d Draft
	err := w.LLM.CompleteJSON(ctx, voice, prompt, &d, func() error {
		if err := checkDraft(&d, 900, 2, 5); err != nil {
			return err
		}
		return ValidatePoll(d.Question, d.Options)
	})
	if err != nil {
		return nil, err
	}
	d.Question = strings.TrimSpace(d.Question)
	for i := range d.Options {
		d.Options[i] = strings.TrimSpace(d.Options[i])
	}
	d.Hashtags = w.withDefaults(d.Hashtags)
	return &d, nil
}

// PromoPost writes one post of the product spotlight series from one angle.
func (w *Writer) PromoPost(ctx context.Context, p PromoProduct, a PromoAngle) (*Draft, error) {
	facts, _ := json.MarshalIndent(map[string]any{
		"product": p.Name, "tagline": p.Tagline, "product_facts": p.Facts, "angle_facts": a.Facts,
	}, "", "  ")
	prompt := fmt.Sprintf(`Write a LinkedIn post that promotes my own product, %s, by showing one concrete use of it. An image of the product is attached.

Audience: %s
Angle: %s

Facts (the only facts you may use about the product):
%s

Requirements:
- 110 to 200 words.
- First line is a hook about the reader's problem or situation from the angle. Do not open with the product name, "I'm excited" or a question about whether they have heard of it.
- Show the problem, then how %s handles it, as a short example from the reader's point of view, using only the facts. 2 to 3 bullet lines are fine.
- Soft-sell: a founder sharing what he built, not an advert. No prices, discounts, free trials, user numbers or testimonials unless they are in the facts.
- End with one line inviting readers to try it (no URL), then one short question to readers.
- Do not write the link; a "Try it:" line with the URL is added after your text automatically.
- 3 to 5 hashtags (words only, no # sign) for the audience and the use case.

JSON shape: {"text": "...", "hashtags": ["..."]}`, p.Name, a.Audience, a.Angle, facts, p.Name)

	var d Draft
	err := w.LLM.CompleteJSON(ctx, voice, prompt, &d, func() error {
		return checkDraft(&d, 2400, 3, 6)
	})
	if err != nil {
		return nil, err
	}
	d.Hashtags = w.withDefaults(d.Hashtags)
	return &d, nil
}

// ValidatePoll applies LinkedIn's poll limits.
func ValidatePoll(question string, options []string) error {
	q := strings.TrimSpace(question)
	if n := utf8.RuneCountInString(q); n == 0 || n > 140 {
		return fmt.Errorf("question must be 1-140 characters, got %d", n)
	}
	if len(options) < 2 || len(options) > 4 {
		return fmt.Errorf("need 2-4 options, got %d", len(options))
	}
	seen := map[string]bool{}
	for _, o := range options {
		o = strings.TrimSpace(o)
		if n := utf8.RuneCountInString(o); n == 0 || n > 30 {
			return fmt.Errorf("option %q must be 1-30 characters, got %d", o, n)
		}
		if seen[strings.ToLower(o)] {
			return fmt.Errorf("duplicate option %q", o)
		}
		seen[strings.ToLower(o)] = true
	}
	return nil
}

func checkDraft(d *Draft, maxRunes, minTags, maxTags int) error {
	d.Text = strings.TrimSpace(d.Text)
	n := utf8.RuneCountInString(d.Text)
	switch {
	case n == 0:
		return errors.New("text is empty")
	case n > maxRunes:
		return fmt.Errorf("text is %d characters, max %d", n, maxRunes)
	case strings.Contains(d.Text, "[ADD"), strings.Contains(d.Text, "http://"), strings.Contains(d.Text, "https://"):
		return errors.New("text must not contain placeholders or URLs")
	case len(d.Hashtags) < minTags || len(d.Hashtags) > maxTags:
		return fmt.Errorf("need %d-%d hashtags, got %d", minTags, maxTags, len(d.Hashtags))
	}
	return nil
}

func (w *Writer) withDefaults(tags []string) []string {
	return append(append([]string{}, tags...), w.DefaultHashtags...)
}

func bullets(xs []string, empty string) string {
	if len(xs) == 0 {
		return empty + "\n"
	}
	var sb strings.Builder
	for _, x := range xs {
		sb.WriteString("- " + x + "\n")
	}
	return sb.String()
}
