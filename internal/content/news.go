package content

import (
	"context"
	"html"
	"net/http"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/mmcdole/gofeed"
)

// NewsItem is a candidate story from an RSS/Atom feed.
type NewsItem struct {
	Title     string
	URL       string
	Source    string
	Summary   string
	Published time.Time
}

// FetchNews pulls recent items from all feeds concurrently, newest first, up to perFeed from each feed.
func FetchNews(ctx context.Context, feeds []string, maxAge time.Duration, perFeed int) ([]NewsItem, []error) {
	var (
		mu    sync.Mutex
		items []NewsItem
		errs  []error
		wg    sync.WaitGroup
	)
	cutoff := time.Now().Add(-maxAge)
	for _, feedURL := range feeds {
		wg.Add(1)
		go func(feedURL string) {
			defer wg.Done()
			fctx, cancel := context.WithTimeout(ctx, 20*time.Second)
			defer cancel()
			fp := gofeed.NewParser()
			fp.Client = &http.Client{Timeout: 20 * time.Second}
			fp.UserAgent = "3logiq-linkedin-bot/1.0 (+https://3logiq.com)"
			feed, err := fp.ParseURLWithContext(feedURL, fctx)
			if err != nil {
				mu.Lock()
				errs = append(errs, err)
				mu.Unlock()
				return
			}
			source := strings.TrimSpace(feed.Title)
			var got []NewsItem
			for _, it := range feed.Items {
				pub := it.PublishedParsed
				if pub == nil {
					pub = it.UpdatedParsed
				}
				if pub == nil || pub.Before(cutoff) || it.Link == "" || strings.TrimSpace(it.Title) == "" {
					continue
				}
				summary := it.Description
				if summary == "" {
					summary = it.Content
				}
				got = append(got, NewsItem{
					Title:     cleanText(it.Title, 200),
					URL:       strings.TrimSpace(it.Link),
					Source:    source,
					Summary:   cleanText(summary, 500),
					Published: *pub,
				})
			}
			sort.Slice(got, func(i, j int) bool { return got[i].Published.After(got[j].Published) })
			if len(got) > perFeed {
				got = got[:perFeed]
			}
			mu.Lock()
			items = append(items, got...)
			mu.Unlock()
		}(feedURL)
	}
	wg.Wait()
	sort.Slice(items, func(i, j int) bool { return items[i].Published.After(items[j].Published) })
	return items, errs
}

var (
	tagRe   = regexp.MustCompile(`<[^>]*>`)
	spaceRe = regexp.MustCompile(`\s+`)
)

func cleanText(s string, max int) string {
	s = html.UnescapeString(tagRe.ReplaceAllString(s, " "))
	s = strings.TrimSpace(spaceRe.ReplaceAllString(s, " "))
	if r := []rune(s); len(r) > max {
		s = string(r[:max]) + "…"
	}
	return s
}
