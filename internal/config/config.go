// Package config loads the bot's settings from environment variables.
package config

import (
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"
)

type Mode string

const (
	ModeReview Mode = "review" // drafts wait for approval in the admin page
	ModeAuto   Mode = "auto"   // drafts are approved automatically
)

type Config struct {
	ListenAddr  string
	BaseURL     string // public URL behind CloudPanel, e.g. https://linkedin-bot.3logiq.com
	DatabaseURL string

	AdminUser     string
	AdminPassword string
	TokenKey      []byte // 32-byte AES key that encrypts the LinkedIn token at rest

	LinkedInClientID     string
	LinkedInClientSecret string
	LinkedInAPIVersion   string

	LLMProvider    string // gemini | anthropic
	GeminiKey      string
	GeminiModel    string
	GeminiFallback []string // tried in order when GeminiModel is out of quota, busy or unknown
	AnthropicKey   string
	AnthropicModel string

	Location *time.Location
	Mode     Mode
	DryRun   bool

	ProjectTimes []Clock
	NewsTimes    []Clock
	PollTimes    []Clock
	PollDays     map[time.Weekday]bool
	PollDuration string
	PromoTimes   []Clock
	PromoDays    map[time.Weekday]bool // empty = no promo series

	DraftLead   time.Duration // how long before a slot its draft is written
	ReviewGrace time.Duration // how long an unapproved draft may sit past its slot before it expires

	ProjectsFile    string
	PromoFile       string
	ImagesDir       string
	RepeatProjects  bool
	NewsFeeds       []string
	NewsMaxAge      time.Duration
	DefaultHashtags []string

	SMTPHost  string
	SMTPPort  int
	SMTPUser  string
	SMTPPass  string
	AlertFrom string
	AlertTo   string
}

// Clock is a wall-clock time of day in the configured location.
type Clock struct{ Hour, Minute int }

func (c Clock) String() string { return fmt.Sprintf("%02d:%02d", c.Hour, c.Minute) }

// Load reads the full configuration the service needs.
func Load() (*Config, error) {
	var errs []string
	req := func(k string) string {
		v := strings.TrimSpace(os.Getenv(k))
		if v == "" {
			errs = append(errs, k+" is required")
		}
		return v
	}
	c := loadCommon(&errs)
	c.ListenAddr = env("LISTEN_ADDR", ":8080")
	c.BaseURL = strings.TrimRight(req("APP_BASE_URL"), "/")
	c.DatabaseURL = req("DATABASE_URL")
	c.AdminUser = env("ADMIN_USER", "admin")
	c.AdminPassword = req("ADMIN_PASSWORD")
	c.LinkedInClientID = req("LINKEDIN_CLIENT_ID")
	c.LinkedInClientSecret = req("LINKEDIN_CLIENT_SECRET")
	c.LinkedInAPIVersion = env("LINKEDIN_API_VERSION", "202609")
	c.Mode = Mode(strings.ToLower(env("MODE", "review")))
	c.DryRun = envBool("DRY_RUN", false)
	c.RepeatProjects = envBool("REPEAT_PROJECTS", false)
	c.SMTPHost = env("SMTP_HOST", "")
	c.SMTPUser = env("SMTP_USER", "")
	c.SMTPPass = env("SMTP_PASS", "")
	c.AlertFrom = env("ALERT_FROM", "")
	c.AlertTo = env("ALERT_TO", "")

	if len(c.AdminPassword) > 0 && len(c.AdminPassword) < 12 {
		errs = append(errs, "ADMIN_PASSWORD must be at least 12 characters")
	}
	if c.Mode != ModeReview && c.Mode != ModeAuto {
		errs = append(errs, "MODE must be review or auto")
	}

	key, err := base64.StdEncoding.DecodeString(req("TOKEN_ENCRYPTION_KEY"))
	if err == nil && len(key) != 32 {
		err = errors.New("must decode to 32 bytes")
	}
	if err != nil && os.Getenv("TOKEN_ENCRYPTION_KEY") != "" {
		errs = append(errs, "TOKEN_ENCRYPTION_KEY: "+err.Error()+" (generate with: openssl rand -base64 32)")
	}
	c.TokenKey = key

	parseClocks := func(key, def string) []Clock {
		var out []Clock
		for _, s := range list(env(key, def)) {
			ck, err := parseClock(s)
			if err != nil {
				errs = append(errs, key+": "+err.Error())
				continue
			}
			out = append(out, ck)
		}
		return out
	}
	c.ProjectTimes = parseClocks("PROJECT_TIMES", "08:40,18:10")
	c.NewsTimes = parseClocks("NEWS_TIMES", "12:35")
	c.PollTimes = parseClocks("POLL_TIMES", "15:20")

	c.PromoTimes = parseClocks("PROMO_TIMES", "10:15")
	c.PollDays = parseDays("POLL_DAYS", "TUE,FRI", &errs)
	c.PromoDays = parseDays("PROMO_DAYS", "WED,SAT", &errs)

	c.DraftLead = envDuration("DRAFT_LEAD", 3*time.Hour, &errs)
	c.ReviewGrace = envDuration("REVIEW_GRACE", 2*time.Hour, &errs)

	if c.SMTPPort, err = strconv.Atoi(env("SMTP_PORT", "587")); err != nil {
		errs = append(errs, "SMTP_PORT must be a number")
	}
	if c.SMTPHost != "" && (c.AlertFrom == "" || c.AlertTo == "") {
		errs = append(errs, "ALERT_FROM and ALERT_TO are required when SMTP_HOST is set")
	}

	if len(errs) > 0 {
		return nil, errors.New("config: " + strings.Join(errs, "; "))
	}
	return c, nil
}

// LoadPreview reads only what `linkedin-bot preview` needs: the writer, feeds and project file.
func LoadPreview() (*Config, error) {
	var errs []string
	c := loadCommon(&errs)
	if len(errs) > 0 {
		return nil, errors.New("config: " + strings.Join(errs, "; "))
	}
	return c, nil
}

func loadCommon(errs *[]string) *Config {
	c := &Config{
		LLMProvider:     strings.ToLower(env("LLM_PROVIDER", "gemini")),
		GeminiKey:       env("GEMINI_API_KEY", ""),
		GeminiModel:     env("GEMINI_MODEL", "gemini-3.7-flash"),
		GeminiFallback:  fallbackList(env("GEMINI_FALLBACK_MODELS", "gemini-3.8-flash,gemini-3.5-flash,gemini-3.5-flash-lite")),
		AnthropicKey:    env("ANTHROPIC_API_KEY", ""),
		AnthropicModel:  env("ANTHROPIC_MODEL", "claude-haiku-5-5"),
		PollDuration:    strings.ToUpper(env("POLL_DURATION", "THREE_DAYS")),
		ProjectsFile:    env("PROJECTS_FILE", firstExisting("/app/data/projects.json", "data/projects.json")),
		PromoFile:       env("PROMO_FILE", firstExisting("/app/data/promo.json", "data/promo.json")),
		ImagesDir:       env("IMAGES_DIR", firstExisting("/app/data/images", "data/images")),
		NewsFeeds:       list(env("NEWS_FEEDS", "https://hnrss.org/frontpage?points=150,https://techcrunch.com/feed/,https://www.theverge.com/rss/tech/index.xml,https://feeds.arstechnica.com/arstechnica/technology-lab,https://go.dev/blog/feed.atom")),
		DefaultHashtags: list(env("DEFAULT_HASHTAGS", "")),
	}
	switch c.LLMProvider {
	case "gemini":
		if c.GeminiKey == "" {
			*errs = append(*errs, "GEMINI_API_KEY is required (get one free at https://aistudio.google.com/apikey)")
		}
	case "anthropic":
		if c.AnthropicKey == "" {
			*errs = append(*errs, "ANTHROPIC_API_KEY is required when LLM_PROVIDER=anthropic")
		}
	default:
		*errs = append(*errs, "LLM_PROVIDER must be gemini or anthropic")
	}
	switch c.PollDuration {
	case "ONE_DAY", "THREE_DAYS", "SEVEN_DAYS", "FOURTEEN_DAYS":
	default:
		*errs = append(*errs, "POLL_DURATION must be ONE_DAY, THREE_DAYS, SEVEN_DAYS or FOURTEEN_DAYS")
	}
	var err error
	if c.Location, err = time.LoadLocation(env("TIMEZONE", "Asia/Colombo")); err != nil {
		*errs = append(*errs, "TIMEZONE: "+err.Error())
	}
	c.NewsMaxAge = envDuration("NEWS_MAX_AGE", 36*time.Hour, errs)
	return c
}

func firstExisting(paths ...string) string {
	for _, p := range paths {
		if _, err := os.Stat(p); err == nil {
			return p
		}
	}
	return paths[0]
}

func (c *Config) RedirectURL() string { return c.BaseURL + "/oauth/callback" }
func (c *Config) MailEnabled() bool   { return c.SMTPHost != "" }

var weekdays = map[string]time.Weekday{
	"SUN": time.Sunday, "MON": time.Monday, "TUE": time.Tuesday, "WED": time.Wednesday,
	"THU": time.Thursday, "FRI": time.Friday, "SAT": time.Saturday,
}

// parseDays reads a list like "TUE,FRI". "none" (or "off") turns that post type off.
func parseDays(key, def string, errs *[]string) map[time.Weekday]bool {
	out := map[time.Weekday]bool{}
	v := env(key, def)
	if strings.EqualFold(v, "none") || strings.EqualFold(v, "off") {
		return out
	}
	for _, d := range list(v) {
		wd, ok := weekdays[strings.ToUpper(d[:min(3, len(d))])]
		if !ok {
			*errs = append(*errs, key+": unknown day "+d)
			continue
		}
		out[wd] = true
	}
	return out
}

func parseClock(s string) (Clock, error) {
	t, err := time.Parse("15:04", strings.TrimSpace(s))
	if err != nil {
		return Clock{}, fmt.Errorf("bad time %q, want HH:MM", s)
	}
	return Clock{t.Hour(), t.Minute()}, nil
}

func env(k, def string) string {
	if v := strings.TrimSpace(os.Getenv(k)); v != "" {
		return v
	}
	return def
}

func envBool(k string, def bool) bool {
	v, err := strconv.ParseBool(env(k, strconv.FormatBool(def)))
	if err != nil {
		return def
	}
	return v
}

func envDuration(k string, def time.Duration, errs *[]string) time.Duration {
	v := os.Getenv(k)
	if v == "" {
		return def
	}
	d, err := time.ParseDuration(v)
	if err != nil {
		*errs = append(*errs, k+": "+err.Error())
		return def
	}
	return d
}

// fallbackList is list(), except "none" (or "off") means no fallback models.
func fallbackList(s string) []string {
	if strings.EqualFold(s, "none") || strings.EqualFold(s, "off") {
		return nil
	}
	return list(s)
}

func list(s string) []string {
	var out []string
	for _, p := range strings.Split(s, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}
