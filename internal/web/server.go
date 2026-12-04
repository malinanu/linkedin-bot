// Package web serves the small admin page: connect LinkedIn, review the queue, approve or edit drafts.
package web

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"embed"
	"encoding/hex"
	"errors"
	"fmt"
	"html/template"
	"log/slog"
	"net/http"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/malinanu/linkedin-bot/internal/bot"
	"github.com/malinanu/linkedin-bot/internal/config"
	"github.com/malinanu/linkedin-bot/internal/content"
	"github.com/malinanu/linkedin-bot/internal/linkedin"
	"github.com/malinanu/linkedin-bot/internal/store"
)

//go:embed templates/*.html
var templatesFS embed.FS

type Server struct {
	Cfg   *config.Config
	Store *store.Store
	LI    *linkedin.Client
	Bot   *bot.Bot
	Log   *slog.Logger
	Model string // e.g. "gemini gemini-3.7-flash", shown on the page

	csrf string
	tpl  *template.Template
}

func (s *Server) Handler() http.Handler {
	s.csrf = randomHex(32)
	s.tpl = template.Must(template.New("").Funcs(template.FuncMap{
		"local":     func(t time.Time) string { return t.In(s.Cfg.Location).Format("Mon 2 Jan, 15:04") },
		"join":      strings.Join,
		"postURL":   linkedin.PostURL,
		"editable":  editable,
		"daysLeft":  func(t time.Time) int { return int(time.Until(t).Hours() / 24) },
		"lower":     func(s string) string { return strings.ReplaceAll(strings.ToLower(s), "_", " ") },
		"isProject": func(k store.Kind) bool { return k == store.KindProject },
		"isNews":    func(k store.Kind) bool { return k == store.KindNews },
		"isPoll":    func(k store.Kind) bool { return k == store.KindPoll },
		"isPromo":   func(k store.Kind) bool { return k == store.KindPromo },
		"linkLabel": func(k store.Kind) string {
			if k == store.KindPromo {
				return "Try it:"
			}
			return "Live:"
		},
		"inputTime": func(t time.Time) string { return t.In(s.Cfg.Location).Format(inputLayout) },
		"defaultAt": s.defaultAt,
	}).ParseFS(templatesFS, "templates/*.html"))

	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", s.health)
	mux.HandleFunc("GET /oauth/callback", s.auth(s.callback))
	mux.HandleFunc("GET /{$}", s.auth(s.index))
	mux.HandleFunc("GET /connect", s.auth(s.connect))
	mux.HandleFunc("GET /images/{name}", s.auth(s.image))
	mux.HandleFunc("POST /tick", s.auth(s.form(s.runTick)))
	mux.HandleFunc("POST /preview", s.auth(s.form(s.preview)))
	mux.HandleFunc("POST /posts/new", s.auth(s.form(s.newPost)))
	mux.HandleFunc("POST /posts/from-preview", s.auth(s.form(s.fromPreview)))
	mux.HandleFunc("POST /posts/{id}/{action}", s.auth(s.form(s.postAction)))
	return secureHeaders(mux)
}

func (s *Server) health(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
	defer cancel()
	if err := s.Store.Ping(ctx); err != nil {
		http.Error(w, "db down", http.StatusServiceUnavailable)
		return
	}
	fmt.Fprint(w, "ok")
}

type pageData struct {
	Cfg        *config.Config
	Model      string
	Projects   []content.Project
	Promo      *content.Promo // nil = promo series off
	CSRF       string
	Account    *store.Account
	Queue      []*store.Post
	History    []*store.Post
	Flash      string
	Error      string
	Remaining  int
	Total      int
	Schedule   []string
	ImageNames map[int64]string
}

func (s *Server) index(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	d := pageData{Cfg: s.Cfg, Model: s.Model, Projects: s.Bot.Projects, Promo: s.Bot.Promo, CSRF: s.csrf, Flash: r.URL.Query().Get("ok"), Error: r.URL.Query().Get("err")}
	acct, err := s.Store.GetAccount(ctx)
	if err != nil && !errors.Is(err, store.ErrNoAccount) {
		s.fail(w, err)
		return
	}
	d.Account = acct
	if d.Queue, err = s.Store.ListQueue(ctx); err != nil {
		s.fail(w, err)
		return
	}
	if d.History, err = s.Store.ListHistory(ctx, 40); err != nil {
		s.fail(w, err)
		return
	}
	used, err := s.Store.UsedProjectIDs(ctx)
	if err != nil {
		s.fail(w, err)
		return
	}
	for _, p := range s.Bot.Projects {
		if p.IsEnabled() {
			d.Total++
			if !used[p.ID] {
				d.Remaining++
			}
		}
	}
	d.Schedule = schedule(s.Cfg, s.Bot.Promo != nil)
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if err := s.tpl.ExecuteTemplate(w, "index.html", d); err != nil {
		s.Log.Error("render", "err", err)
	}
}

func schedule(c *config.Config, promoOn bool) []string {
	clocks := func(cs []config.Clock) string {
		var out []string
		for _, ck := range cs {
			out = append(out, ck.String())
		}
		return strings.Join(out, ", ")
	}
	days := func(set map[time.Weekday]bool) string {
		var out []string
		for _, d := range []time.Weekday{time.Monday, time.Tuesday, time.Wednesday, time.Thursday, time.Friday, time.Saturday, time.Sunday} {
			if set[d] {
				out = append(out, d.String()[:3])
			}
		}
		return strings.Join(out, ", ")
	}
	out := []string{
		"Projects daily at " + clocks(c.ProjectTimes),
		"Tech news daily at " + clocks(c.NewsTimes),
		"Polls on " + days(c.PollDays) + " at " + clocks(c.PollTimes),
	}
	if promoOn && len(c.PromoDays) > 0 {
		out = append(out, "Promos on "+days(c.PromoDays)+" at "+clocks(c.PromoTimes))
	}
	return out
}

// targetID is the project (project posts) or promo angle (promo posts) a form picked.
func targetID(r *http.Request, kind store.Kind) string {
	switch kind {
	case store.KindProject:
		return r.PostFormValue("project")
	case store.KindPromo:
		return r.PostFormValue("angle")
	}
	return ""
}

func (s *Server) connect(w http.ResponseWriter, r *http.Request) {
	state := randomHex(24)
	if err := s.Store.SaveState(r.Context(), state); err != nil {
		s.fail(w, err)
		return
	}
	http.Redirect(w, r, s.LI.AuthURL(state), http.StatusFound)
}

func (s *Server) callback(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	q := r.URL.Query()
	if e := q.Get("error"); e != "" {
		s.redirect(w, r, "", "LinkedIn said: "+e+" "+q.Get("error_description"))
		return
	}
	ok, err := s.Store.ConsumeState(ctx, q.Get("state"))
	if err != nil {
		s.fail(w, err)
		return
	}
	if !ok {
		s.redirect(w, r, "", "Login link expired or was already used. Click Connect again.")
		return
	}
	tok, err := s.LI.Exchange(ctx, q.Get("code"))
	if err != nil {
		s.redirect(w, r, "", "Token exchange failed: "+err.Error())
		return
	}
	me, err := s.LI.Me(ctx, tok.AccessToken)
	if err != nil {
		s.redirect(w, r, "", "Could not read your LinkedIn profile: "+err.Error())
		return
	}
	if err := s.Store.SaveAccount(ctx, store.Account{AccessToken: tok.AccessToken, ExpiresAt: tok.ExpiresAt, PersonURN: me.URN, DisplayName: me.Name, Scopes: tok.Scope}); err != nil {
		s.fail(w, err)
		return
	}
	s.Log.Info("linkedin connected", "member", me.Name, "expires", tok.ExpiresAt)
	s.redirect(w, r, "Connected as "+me.Name+".", "")
}

func (s *Server) image(w http.ResponseWriter, r *http.Request) {
	name := filepath.Base(r.PathValue("name"))
	if name == "." || strings.HasPrefix(name, ".") {
		http.NotFound(w, r)
		return
	}
	http.ServeFile(w, r, filepath.Join(s.Cfg.ImagesDir, name))
}

func (s *Server) runTick(w http.ResponseWriter, r *http.Request) {
	s.Bot.Tick(r.Context())
	s.redirect(w, r, "Checked the schedule: upcoming drafts written, due posts sent.", "")
}

type previewData struct {
	CSRF    string
	Model   string
	Post    *store.Post
	Text    string
	Chars   int
	Err     string
	Elapsed time.Duration
}

// preview writes a sample post with the live model and shows it. Nothing is saved or posted.
func (s *Server) preview(w http.ResponseWriter, r *http.Request) {
	start := time.Now()
	d := previewData{CSRF: s.csrf, Model: s.Model}
	kind := store.Kind(r.PostFormValue("kind"))
	p, err := s.Bot.Preview(r.Context(), kind, targetID(r, kind))
	if err != nil {
		d.Err = err.Error()
	} else {
		d.Post, d.Text, d.Chars = p, bot.PlainText(p), len([]rune(bot.Commentary(p)))
	}
	d.Elapsed = time.Since(start).Round(100 * time.Millisecond)
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if err := s.tpl.ExecuteTemplate(w, "preview.html", d); err != nil {
		s.Log.Error("render", "err", err)
	}
}

func (s *Server) postAction(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	var ok bool
	msg := ""
	switch r.PathValue("action") {
	case "approve":
		if err = s.ready(ctx, id); err != nil {
			break
		}
		ok, err = s.Store.SetStatus(ctx, id, store.StatusApproved, store.StatusDraft, store.StatusFailed)
		msg = "Approved. It will post at its scheduled time."
	case "unapprove":
		ok, err = s.Store.SetStatus(ctx, id, store.StatusDraft, store.StatusApproved)
		msg = "Moved back to draft."
	case "skip":
		ok, err = s.Store.SetStatus(ctx, id, store.StatusSkipped, store.StatusDraft, store.StatusApproved, store.StatusFailed)
		msg = "Skipped."
	case "publish":
		if err = s.ready(ctx, id); err != nil {
			break
		}
		ok, err = s.Store.PublishNow(ctx, id)
		if ok && err == nil {
			s.Bot.Tick(ctx)
			p, gerr := s.Store.GetPost(ctx, id)
			switch {
			case gerr != nil:
				err = gerr
			case p.Status == store.StatusPublished:
				msg = "Published."
			default:
				reason := firstLine(p.Note)
				if a, aerr := s.Store.GetAccount(ctx); aerr != nil || a.ExpiresAt.Before(time.Now()) {
					reason = "LinkedIn isn't connected or the token expired. Click Connect; it will post right after."
				}
				s.redirect(w, r, "", "Not published yet: "+reason)
				return
			}
		}
	case "reschedule":
		var at time.Time
		if at, err = s.parseAt(r); err != nil {
			break
		}
		if at.Before(time.Now().Add(time.Minute)) {
			err = errors.New("pick a time at least a minute in the future (use Post now to send it right away)")
			break
		}
		var newID int64
		label := at.In(s.Cfg.Location).Format("Mon 2 Jan 15:04")
		newID, err = s.Store.Reschedule(ctx, id, at, r.PostFormValue("approve") != "", label)
		ok = err == nil
		msg = fmt.Sprintf("Scheduled for %s (post #%d).", label, newID)
	case "regenerate":
		err = s.Bot.Regenerate(context.WithoutCancel(ctx), id) // 1–3 min model call: finish even if the proxy stops waiting
		ok, msg = err == nil, "Rewritten. Check the new draft."
	case "save":
		ok, err = s.save(r, id)
		msg = "Saved."
	default:
		http.NotFound(w, r)
		return
	}
	switch {
	case err != nil:
		s.redirect(w, r, "", err.Error())
	case !ok:
		s.redirect(w, r, "", "That post can no longer be changed.")
	default:
		s.redirect(w, r, msg, "")
	}
}

func (s *Server) save(r *http.Request, id int64) (bool, error) {
	p, err := s.Store.GetPost(r.Context(), id)
	if err != nil {
		return false, err
	}
	body := strings.TrimSpace(strings.ReplaceAll(r.PostFormValue("body"), "\r\n", "\n"))
	if body == "" {
		return false, errors.New("post text cannot be empty")
	}
	tags := splitHashtags(r.PostFormValue("hashtags"))
	question, options := p.PollQuestion, p.PollOptions
	if p.Kind == store.KindPoll {
		question = strings.TrimSpace(r.PostFormValue("poll_question"))
		options = splitLines(r.PostFormValue("poll_options"))
		if err := content.ValidatePoll(question, options); err != nil {
			return false, err
		}
	}
	return s.Store.UpdateContent(r.Context(), id, body, tags, question, options)
}

// ---- adding posts by hand ----

// newPost queues a post for a time Malin picked: written by the model (mode=ai) or left blank to write by hand.
func (s *Server) newPost(w http.ResponseWriter, r *http.Request) {
	at, err := s.parseAt(r)
	if err != nil {
		s.redirect(w, r, "", err.Error())
		return
	}
	kind := store.Kind(r.PostFormValue("kind"))
	project := targetID(r, kind)
	when := at.In(s.Cfg.Location).Format("Mon 2 Jan 15:04")
	if r.PostFormValue("mode") == "blank" {
		if _, err := s.Bot.AddBlank(r.Context(), kind, project, at); err != nil {
			s.redirect(w, r, "", err.Error())
			return
		}
		s.redirect(w, r, fmt.Sprintf("Blank %s post added for %s. Write it in the queue, then Approve.", kind, when), "")
		return
	}
	// The model call takes 1–3 minutes; finish it even if the browser or proxy stops waiting.
	p, err := s.Bot.AddManual(context.WithoutCancel(r.Context()), kind, project, at, r.PostFormValue("approve") != "")
	if err != nil {
		s.redirect(w, r, "", err.Error())
		return
	}
	s.redirect(w, r, fmt.Sprintf("New %s post (%s) queued for %s.", kind, p.Status, when), "")
}

// fromPreview queues the post the preview page showed, without asking the model again.
func (s *Server) fromPreview(w http.ResponseWriter, r *http.Request) {
	at, err := s.parseAt(r)
	if err != nil {
		s.redirect(w, r, "", err.Error())
		return
	}
	p := &store.Post{
		Kind:         store.Kind(r.PostFormValue("kind")),
		ScheduledAt:  at,
		Body:         strings.ReplaceAll(r.PostFormValue("body"), "\r\n", "\n"),
		Hashtags:     splitHashtags(r.PostFormValue("hashtags")),
		ProjectID:    r.PostFormValue("project_id"),
		PromoAngle:   r.PostFormValue("promo_angle"),
		ImageFile:    r.PostFormValue("image_file"), // kept only if it is one of that project's or angle's images
		ArticleURL:   strings.TrimSpace(r.PostFormValue("article_url")),
		ArticleTitle: strings.TrimSpace(r.PostFormValue("article_title")),
		ArticleDesc:  strings.TrimSpace(r.PostFormValue("article_desc")),
		PollQuestion: strings.TrimSpace(r.PostFormValue("poll_question")),
		PollOptions:  splitLines(strings.Join(r.PostForm["poll_option"], "\n")),
	}
	if err := s.Bot.AddFromPreview(r.Context(), p, r.PostFormValue("approve") != ""); err != nil {
		s.redirect(w, r, "", "Couldn't add it to the queue: "+err.Error())
		return
	}
	s.redirect(w, r, fmt.Sprintf("Preview added to the queue for %s (%s).", at.In(s.Cfg.Location).Format("Mon 2 Jan 15:04"), p.Status), "")
}

const inputLayout = "2006-01-02T15:04" // <input type="datetime-local">

// parseAt reads the "at" field as a local time in the bot's timezone.
func (s *Server) parseAt(r *http.Request) (time.Time, error) {
	v := strings.TrimSpace(r.PostFormValue("at"))
	if v == "" {
		return time.Time{}, errors.New("pick a date and time")
	}
	t, err := time.ParseInLocation(inputLayout, v, s.Cfg.Location)
	if err != nil {
		return time.Time{}, fmt.Errorf("couldn't read the time %q", v)
	}
	return t, nil
}

// defaultAt is the next whole hour, as a datetime-local value.
func (s *Server) defaultAt() string {
	return time.Now().In(s.Cfg.Location).Add(time.Hour).Truncate(time.Hour).Format(inputLayout)
}

func (s *Server) ready(ctx context.Context, id int64) error {
	p, err := s.Store.GetPost(ctx, id)
	if err != nil {
		return err
	}
	return bot.Ready(p)
}

func splitHashtags(v string) []string {
	var tags []string
	for _, t := range strings.Split(v, ",") {
		if t = linkedin.CleanHashtag(t); t != "" {
			tags = append(tags, t)
		}
	}
	return tags
}

func splitLines(v string) []string {
	var out []string
	for _, o := range strings.Split(v, "\n") {
		if o = strings.TrimSpace(o); o != "" {
			out = append(out, o)
		}
	}
	return out
}

// ---- helpers ----

func editable(st store.Status) bool {
	return st == store.StatusDraft || st == store.StatusApproved || st == store.StatusFailed
}

func (s *Server) redirect(w http.ResponseWriter, r *http.Request, ok, errMsg string) {
	u := "/"
	if ok != "" {
		u += "?ok=" + urlQuery(ok)
	} else if errMsg != "" {
		u += "?err=" + urlQuery(errMsg)
	}
	http.Redirect(w, r, u, http.StatusSeeOther)
}

func (s *Server) fail(w http.ResponseWriter, err error) {
	s.Log.Error("request failed", "err", err)
	http.Error(w, "internal error", http.StatusInternalServerError)
}

// auth protects the admin with HTTP Basic auth (run it behind CloudPanel's HTTPS only).
func (s *Server) auth(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		u, p, ok := r.BasicAuth()
		if !ok || subtle.ConstantTimeCompare([]byte(u), []byte(s.Cfg.AdminUser)) != 1 ||
			subtle.ConstantTimeCompare([]byte(p), []byte(s.Cfg.AdminPassword)) != 1 {
			w.Header().Set("WWW-Authenticate", `Basic realm="linkedin-bot", charset="UTF-8"`)
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		next(w, r)
	}
}

// form checks the CSRF token on every POST.
func (s *Server) form(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
		if err := r.ParseForm(); err != nil {
			http.Error(w, "bad form", http.StatusBadRequest)
			return
		}
		if subtle.ConstantTimeCompare([]byte(r.PostFormValue("csrf")), []byte(s.csrf)) != 1 {
			http.Error(w, "form expired, reload the page", http.StatusForbidden)
			return
		}
		next(w, r)
	}
}

func secureHeaders(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Security-Policy", "default-src 'none'; img-src 'self'; style-src 'unsafe-inline'; form-action 'self' https://www.linkedin.com; frame-ancestors 'none'; base-uri 'none'")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("Cache-Control", "no-store")
		h.ServeHTTP(w, r)
	})
}

func randomHex(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b)
}

func firstLine(s string) string {
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		return s[:i]
	}
	if s == "" {
		return "check the queue for details"
	}
	return s
}

func urlQuery(s string) string {
	if len(s) > 400 {
		s = s[:400]
	}
	return url.QueryEscape(s)
}
