// Command linkedin-bot posts portfolio projects, tech news and polls to LinkedIn on a schedule.
//
//	linkedin-bot                      run the scheduler and admin page
//	linkedin-bot preview [what] [id]  write sample posts to stdout; nothing is saved or posted
//	                                  what = all | project | news | poll | promo
//	                                  (id = project id or promo angle id, optional)
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"
	_ "time/tzdata" // the distroless image has no zoneinfo
	"unicode/utf8"

	"github.com/malinanu/linkedin-bot/internal/bot"
	"github.com/malinanu/linkedin-bot/internal/config"
	"github.com/malinanu/linkedin-bot/internal/content"
	"github.com/malinanu/linkedin-bot/internal/linkedin"
	"github.com/malinanu/linkedin-bot/internal/llm"
	"github.com/malinanu/linkedin-bot/internal/notify"
	"github.com/malinanu/linkedin-bot/internal/secret"
	"github.com/malinanu/linkedin-bot/internal/store"
	"github.com/malinanu/linkedin-bot/internal/web"
)

func main() {
	log := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: slog.LevelInfo}))
	var err error
	if len(os.Args) > 1 && os.Args[1] == "preview" {
		err = preview(os.Args[2:])
	} else {
		err = run(log)
	}
	if err != nil {
		log.Error("fatal", "err", err)
		os.Exit(1)
	}
}

func newWriter(cfg *config.Config) (*content.Writer, llm.Completer) {
	gemini := func(model string) llm.Completer {
		g := llm.NewGemini(cfg.GeminiKey, model)
		if u := os.Getenv("GEMINI_BASE_URL"); u != "" { // for tests and proxies
			g.BaseURL = strings.TrimRight(u, "/")
		}
		return g
	}
	// Each Gemini model has its own free-tier quota: when one runs out, the next one writes the post.
	chain := []llm.Completer{gemini(cfg.GeminiModel)}
	for _, m := range cfg.GeminiFallback {
		if m != cfg.GeminiModel {
			chain = append(chain, gemini(m))
		}
	}
	var c llm.Completer = &llm.Fallback{Models: chain, Cooldown: 30 * time.Minute}
	if cfg.LLMProvider == "anthropic" {
		c = llm.NewAnthropic(cfg.AnthropicKey, cfg.AnthropicModel)
	}
	return &content.Writer{LLM: llm.JSON{C: c}, DefaultHashtags: cfg.DefaultHashtags}, c
}

func newsFetcher(cfg *config.Config) bot.NewsFetcher {
	return func(ctx context.Context) ([]content.NewsItem, []error) {
		return content.FetchNews(ctx, cfg.NewsFeeds, cfg.NewsMaxAge, 4)
	}
}

func run(log *slog.Logger) error {
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	box, err := secret.New(cfg.TokenKey)
	if err != nil {
		return err
	}
	st, err := store.Open(ctx, cfg.DatabaseURL, box)
	if err != nil {
		return err
	}
	defer st.Close()
	if err := st.Migrate(ctx); err != nil {
		return err
	}
	projects, err := content.LoadProjects(cfg.ProjectsFile)
	if err != nil {
		return err
	}
	promo, err := content.LoadPromo(cfg.PromoFile)
	if err != nil {
		return err
	}

	var notifier notify.Notifier = notify.Log{L: log}
	if cfg.MailEnabled() {
		notifier = notify.SMTP{Host: cfg.SMTPHost, Port: cfg.SMTPPort, User: cfg.SMTPUser, Pass: cfg.SMTPPass, From: cfg.AlertFrom, To: cfg.AlertTo, L: log}
	}

	li := linkedin.New(cfg.LinkedInClientID, cfg.LinkedInClientSecret, cfg.RedirectURL(), cfg.LinkedInAPIVersion)
	writer, model := newWriter(cfg)
	b := &bot.Bot{
		Cfg: cfg, Store: st, LinkedIn: li, Writer: writer, Notify: notifier, Log: log,
		Projects: projects, Promo: promo, Now: time.Now, News: newsFetcher(cfg),
	}

	srv := &http.Server{
		Addr:              cfg.ListenAddr,
		Handler:           (&web.Server{Cfg: cfg, Store: st, LI: li, Bot: b, Log: log, Model: model.Name()}).Handler(),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      5 * time.Minute, // "Post now", "Rewrite" and "Preview" call LinkedIn and the model inline
		IdleTimeout:       2 * time.Minute,
	}
	go func() {
		log.Info("admin listening", "addr", cfg.ListenAddr, "url", cfg.BaseURL, "mode", cfg.Mode, "dry_run", cfg.DryRun,
			"writer", model.Name(), "projects", len(projects))
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Error("http server", "err", err)
			stop()
		}
	}()

	b.Run(ctx)

	shutdown, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	return srv.Shutdown(shutdown)
}

// preview prints sample posts. It needs only the model key: no database, no LinkedIn.
func preview(args []string) error {
	cfg, err := config.LoadPreview()
	if err != nil {
		return err
	}
	projects, err := content.LoadProjects(cfg.ProjectsFile)
	if err != nil {
		return err
	}
	promo, err := content.LoadPromo(cfg.PromoFile)
	if err != nil {
		return err
	}
	writer, model := newWriter(cfg)
	b := &bot.Bot{
		Cfg: cfg, Writer: writer, Projects: projects, Promo: promo, Now: time.Now, News: newsFetcher(cfg),
		Log: slog.New(slog.NewTextHandler(os.Stderr, nil)),
	}

	what, id := "all", ""
	if len(args) > 0 {
		what = strings.ToLower(args[0])
	}
	if len(args) > 1 {
		id = args[1]
	}
	kinds := []store.Kind{store.Kind(what)}
	if what == "all" {
		kinds = []store.Kind{store.KindProject, store.KindNews, store.KindPoll}
		if promo != nil {
			kinds = append(kinds, store.KindPromo)
		}
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	fmt.Printf("Writer: %s · nothing is saved or posted\n", model.Name())
	failed := 0
	for _, k := range kinds {
		fmt.Printf("\n==================== %s ====================\n", strings.ToUpper(string(k)))
		start := time.Now()
		p, err := b.Preview(ctx, k, id)
		if err != nil {
			fmt.Printf("ERROR: %v\n", err)
			failed++
			continue
		}
		if p.ProjectID != "" {
			fmt.Printf("[project: %s · image: %s]\n\n", p.ProjectID, p.ImageFile)
		}
		if p.PromoAngle != "" {
			fmt.Printf("[angle: %s · image: %s]\n\n", p.PromoAngle, p.ImageFile)
		}
		fmt.Println(bot.PlainText(p))
		if p.Kind == store.KindPoll {
			fmt.Printf("\nPOLL: %s\n", p.PollQuestion)
			for _, o := range p.PollOptions {
				fmt.Printf("  ( ) %s\n", o)
			}
		}
		if p.Kind == store.KindNews {
			fmt.Printf("\n[link card] %s\n%s\n%s (%s)\n", p.ArticleTitle, p.ArticleDesc, p.ArticleURL, p.Note)
		}
		fmt.Printf("\n-- %d characters on LinkedIn · written in %s\n", utf8.RuneCountInString(bot.Commentary(p)), time.Since(start).Round(100*time.Millisecond))
	}
	if failed > 0 {
		return fmt.Errorf("%d preview(s) failed", failed)
	}
	return nil
}
