// Package store keeps the bot's state in PostgreSQL.
package store

import (
	"context"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/malinanu/linkedin-bot/internal/secret"
)

//go:embed migrations/*.sql
var migrations embed.FS

type Store struct {
	db  *pgxpool.Pool
	box *secret.Box
}

func Open(ctx context.Context, url string, box *secret.Box) (*Store, error) {
	cfg, err := pgxpool.ParseConfig(url)
	if err != nil {
		return nil, err
	}
	cfg.MaxConns = 5
	db, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, err
	}
	pingCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if err := db.Ping(pingCtx); err != nil {
		db.Close()
		return nil, fmt.Errorf("store: ping: %w", err)
	}
	return &Store{db: db, box: box}, nil
}

func (s *Store) Close() { s.db.Close() }

func (s *Store) Ping(ctx context.Context) error { return s.db.Ping(ctx) }

// Migrate applies embedded migrations in file-name order, once each.
func (s *Store) Migrate(ctx context.Context) error {
	if _, err := s.db.Exec(ctx, `CREATE TABLE IF NOT EXISTS schema_migrations (name TEXT PRIMARY KEY, applied_at TIMESTAMPTZ NOT NULL DEFAULT now())`); err != nil {
		return err
	}
	entries, err := migrations.ReadDir("migrations")
	if err != nil {
		return err
	}
	names := make([]string, 0, len(entries))
	for _, e := range entries {
		names = append(names, e.Name())
	}
	sort.Strings(names)
	for _, name := range names {
		var done bool
		if err := s.db.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM schema_migrations WHERE name=$1)`, name).Scan(&done); err != nil {
			return err
		}
		if done {
			continue
		}
		sqlText, err := migrations.ReadFile("migrations/" + name)
		if err != nil {
			return err
		}
		err = pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, string(sqlText)); err != nil {
				return err
			}
			_, err := tx.Exec(ctx, `INSERT INTO schema_migrations(name) VALUES ($1)`, name)
			return err
		})
		if err != nil {
			return fmt.Errorf("store: migration %s: %w", name, err)
		}
	}
	return nil
}

// ---- LinkedIn account ----

type Account struct {
	AccessToken string
	ExpiresAt   time.Time
	PersonURN   string
	DisplayName string
	Scopes      string
	ConnectedAt time.Time
}

var ErrNoAccount = errors.New("store: LinkedIn not connected")

func (s *Store) SaveAccount(ctx context.Context, a Account) error {
	sealed, err := s.box.Seal(a.AccessToken)
	if err != nil {
		return err
	}
	_, err = s.db.Exec(ctx, `
		INSERT INTO linkedin_account (id, access_token, expires_at, person_urn, display_name, scopes, connected_at)
		VALUES (1, $1, $2, $3, $4, $5, now())
		ON CONFLICT (id) DO UPDATE SET access_token=EXCLUDED.access_token, expires_at=EXCLUDED.expires_at,
			person_urn=EXCLUDED.person_urn, display_name=EXCLUDED.display_name, scopes=EXCLUDED.scopes, connected_at=now()`,
		sealed, a.ExpiresAt, a.PersonURN, a.DisplayName, a.Scopes)
	return err
}

func (s *Store) GetAccount(ctx context.Context) (*Account, error) {
	var a Account
	var sealed string
	err := s.db.QueryRow(ctx, `SELECT access_token, expires_at, person_urn, display_name, scopes, connected_at FROM linkedin_account WHERE id=1`).
		Scan(&sealed, &a.ExpiresAt, &a.PersonURN, &a.DisplayName, &a.Scopes, &a.ConnectedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNoAccount
	}
	if err != nil {
		return nil, err
	}
	if a.AccessToken, err = s.box.Open(sealed); err != nil {
		return nil, err
	}
	return &a, nil
}

func (s *Store) SaveState(ctx context.Context, state string) error {
	_, err := s.db.Exec(ctx, `DELETE FROM oauth_states WHERE created_at < now() - interval '1 hour'`)
	if err != nil {
		return err
	}
	_, err = s.db.Exec(ctx, `INSERT INTO oauth_states(state) VALUES ($1)`, state)
	return err
}

// ConsumeState returns true once for a state issued in the last 15 minutes.
func (s *Store) ConsumeState(ctx context.Context, state string) (bool, error) {
	tag, err := s.db.Exec(ctx, `DELETE FROM oauth_states WHERE state=$1 AND created_at > now() - interval '15 minutes'`, state)
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() == 1, nil
}

// ---- Posts ----

type Kind string

const (
	KindProject Kind = "project"
	KindNews    Kind = "news"
	KindPoll    Kind = "poll"
	KindPromo   Kind = "promo"
)

type Status string

const (
	StatusDraft     Status = "draft"
	StatusApproved  Status = "approved"
	StatusPublished Status = "published"
	StatusFailed    Status = "failed"
	StatusSkipped   Status = "skipped"
	StatusExpired   Status = "expired"
)

type Post struct {
	ID           int64
	Kind         Kind
	Status       Status
	ScheduledAt  time.Time
	Body         string
	Hashtags     []string
	ProjectID    string
	ImageFile    string
	ImageAlt     string
	ArticleURL   string
	ArticleTitle string
	ArticleDesc  string
	PollQuestion string
	PollOptions  []string
	PollDuration string
	LinkedInURN  string
	Note         string
	Attempts     int
	PublishNow   bool
	Manual       bool   // added by hand / from a preview / rescheduled: not tied to a schedule slot
	PromoAngle   string // promo posts: which angle of promo.json it was written from
	CreatedAt    time.Time
	UpdatedAt    time.Time
	PublishedAt  *time.Time
}

const postCols = `id, kind, status, scheduled_at, body, hashtags, COALESCE(project_id,''), COALESCE(image_file,''), image_alt,
	COALESCE(article_url,''), article_title, article_desc, poll_question, poll_options, poll_duration,
	COALESCE(linkedin_urn,''), note, attempts, publish_now, manual, COALESCE(promo_angle,''), created_at, updated_at, published_at`

func scanPost(row pgx.Row) (*Post, error) {
	var p Post
	var tags, opts []byte
	err := row.Scan(&p.ID, &p.Kind, &p.Status, &p.ScheduledAt, &p.Body, &tags, &p.ProjectID, &p.ImageFile, &p.ImageAlt,
		&p.ArticleURL, &p.ArticleTitle, &p.ArticleDesc, &p.PollQuestion, &opts, &p.PollDuration,
		&p.LinkedInURN, &p.Note, &p.Attempts, &p.PublishNow, &p.Manual, &p.PromoAngle, &p.CreatedAt, &p.UpdatedAt, &p.PublishedAt)
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(tags, &p.Hashtags); err != nil {
		return nil, err
	}
	if err := json.Unmarshal(opts, &p.PollOptions); err != nil {
		return nil, err
	}
	return &p, nil
}

func (s *Store) queryPosts(ctx context.Context, sql string, args ...any) ([]*Post, error) {
	rows, err := s.db.Query(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*Post
	for rows.Next() {
		p, err := scanPost(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

func nullIfEmpty(s string) any {
	if s == "" {
		return nil
	}
	return s
}

// InsertPost stores a post. For slot posts it returns false if the slot is already taken;
// manual posts are never blocked by a slot.
func (s *Store) InsertPost(ctx context.Context, p *Post) (bool, error) {
	tags, _ := json.Marshal(nonNil(p.Hashtags))
	opts, _ := json.Marshal(nonNil(p.PollOptions))
	err := s.db.QueryRow(ctx, `
		INSERT INTO posts (kind, status, scheduled_at, body, hashtags, project_id, image_file, image_alt,
			article_url, article_title, article_desc, poll_question, poll_options, poll_duration, note, manual, promo_angle)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17)
		ON CONFLICT (kind, scheduled_at) WHERE NOT manual DO NOTHING
		RETURNING id`,
		p.Kind, p.Status, p.ScheduledAt, p.Body, tags, nullIfEmpty(p.ProjectID), nullIfEmpty(p.ImageFile), p.ImageAlt,
		nullIfEmpty(p.ArticleURL), p.ArticleTitle, p.ArticleDesc, p.PollQuestion, opts, p.PollDuration, p.Note, p.Manual, nullIfEmpty(p.PromoAngle)).Scan(&p.ID)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	return err == nil, err
}

func nonNil(v []string) []string {
	if v == nil {
		return []string{}
	}
	return v
}

func (s *Store) SlotTaken(ctx context.Context, kind Kind, at time.Time) (bool, error) {
	var ok bool
	err := s.db.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM posts WHERE kind=$1 AND scheduled_at=$2 AND NOT manual)`, kind, at).Scan(&ok)
	return ok, err
}

func (s *Store) GetPost(ctx context.Context, id int64) (*Post, error) {
	return scanPost(s.db.QueryRow(ctx, `SELECT `+postCols+` FROM posts WHERE id=$1`, id))
}

// UsedProjectIDs lists projects that are queued or already on LinkedIn.
func (s *Store) UsedProjectIDs(ctx context.Context) (map[string]bool, error) {
	rows, err := s.db.Query(ctx, `SELECT DISTINCT project_id FROM posts WHERE project_id IS NOT NULL AND status IN ('draft','approved','published')`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	used := map[string]bool{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		used[id] = true
	}
	return used, rows.Err()
}

// ProjectLastPublished maps project IDs to their latest publish time (for REPEAT_PROJECTS).
func (s *Store) ProjectLastPublished(ctx context.Context) (map[string]time.Time, error) {
	rows, err := s.db.Query(ctx, `SELECT project_id, max(published_at) FROM posts
		WHERE kind='project' AND status='published' AND project_id IS NOT NULL GROUP BY project_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]time.Time{}
	for rows.Next() {
		var id string
		var t time.Time
		if err := rows.Scan(&id, &t); err != nil {
			return nil, err
		}
		out[id] = t
	}
	return out, rows.Err()
}

// QueuedProjectIDs lists projects waiting in the queue (draft or approved).
func (s *Store) QueuedProjectIDs(ctx context.Context) (map[string]bool, error) {
	rows, err := s.db.Query(ctx, `SELECT DISTINCT project_id FROM posts WHERE project_id IS NOT NULL AND status IN ('draft','approved')`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]bool{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out[id] = true
	}
	return out, rows.Err()
}

// DuePosts returns approved posts whose time has come, with a 5-minute backoff between attempts.
func (s *Store) DuePosts(ctx context.Context, now time.Time, maxAttempts int) ([]*Post, error) {
	return s.queryPosts(ctx, `SELECT `+postCols+` FROM posts
		WHERE status='approved' AND (scheduled_at <= $1 OR publish_now) AND attempts < $2
		  AND (attempts = 0 OR updated_at < $1 - interval '5 minutes')
		ORDER BY scheduled_at`, now, maxAttempts)
}

func (s *Store) ExpireStaleDrafts(ctx context.Context, cutoff time.Time) (int64, error) {
	tag, err := s.db.Exec(ctx, `UPDATE posts SET status='expired', note='not approved in time', updated_at=now()
		WHERE status='draft' AND scheduled_at < $1 AND NOT publish_now`, cutoff)
	return tag.RowsAffected(), err
}

func (s *Store) MarkPublished(ctx context.Context, id int64, urn string) error {
	_, err := s.db.Exec(ctx, `UPDATE posts SET status='published', linkedin_urn=$2, note='', publish_now=false,
		published_at=now(), updated_at=now(), attempts=attempts+1 WHERE id=$1`, id, urn)
	return err
}

// MarkAttemptFailed records a failed publish at `at` (the bot's clock, which DuePosts' retry backoff
// is measured against, so the two never disagree).
func (s *Store) MarkAttemptFailed(ctx context.Context, id int64, note string, final bool, at time.Time) error {
	status := StatusApproved
	if final {
		status = StatusFailed
	}
	_, err := s.db.Exec(ctx, `UPDATE posts SET status=$2, note=$3, attempts=attempts+1, updated_at=$4 WHERE id=$1`, id, status, truncate(note, 1000), at)
	return err
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n]
}

// SetStatus moves a post between statuses, only from the allowed ones.
func (s *Store) SetStatus(ctx context.Context, id int64, to Status, from ...Status) (bool, error) {
	tag, err := s.db.Exec(ctx, `UPDATE posts SET status=$2, updated_at=now() WHERE id=$1 AND status = ANY($3)`, id, to, statusStrings(from))
	return tag.RowsAffected() == 1, err
}

// PublishNow approves a post and asks the publisher to send it on its next tick.
func (s *Store) PublishNow(ctx context.Context, id int64) (bool, error) {
	tag, err := s.db.Exec(ctx, `UPDATE posts SET status='approved', publish_now=true, attempts=0, note='', updated_at=now()
		WHERE id=$1 AND status IN ('draft','approved','failed','expired')`, id)
	return tag.RowsAffected() == 1, err
}

func (s *Store) UpdateContent(ctx context.Context, id int64, body string, hashtags []string, pollQuestion string, pollOptions []string) (bool, error) {
	tags, _ := json.Marshal(nonNil(hashtags))
	opts, _ := json.Marshal(nonNil(pollOptions))
	tag, err := s.db.Exec(ctx, `UPDATE posts SET body=$2, hashtags=$3,
			poll_question=CASE WHEN kind='poll' THEN $4 ELSE poll_question END,
			poll_options=CASE WHEN kind='poll' THEN $5::jsonb ELSE poll_options END,
			updated_at=now()
		WHERE id=$1 AND status IN ('draft','approved','failed','expired')`, id, body, tags, pollQuestion, opts)
	return tag.RowsAffected() == 1, err
}

// Reschedule copies an unpublished post to a new time as a manual post (draft, or approved if approve).
// The original stays where it is so its slot isn't re-drafted: a queued original becomes skipped,
// and both get a note pointing at the other. Returns the new post's ID.
func (s *Store) Reschedule(ctx context.Context, id int64, at time.Time, approve bool, label string) (int64, error) {
	var newID int64
	err := pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		var st Status
		var manual bool
		if err := tx.QueryRow(ctx, `SELECT status, manual FROM posts WHERE id=$1 FOR UPDATE`, id).Scan(&st, &manual); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return fmt.Errorf("post %d not found", id)
			}
			return err
		}
		if st == StatusPublished {
			return fmt.Errorf("post %d is already on LinkedIn and can't be rescheduled", id)
		}
		status := StatusDraft
		if approve {
			status = StatusApproved
		}
		// A queued manual post holds no slot: just move it.
		if manual && (st == StatusDraft || st == StatusApproved || st == StatusFailed) {
			newID = id
			_, err := tx.Exec(ctx, `UPDATE posts SET scheduled_at=$2, status=$3, attempts=0, publish_now=false, updated_at=now() WHERE id=$1`, id, at, status)
			return err
		}
		if err := tx.QueryRow(ctx, `
			INSERT INTO posts (kind, status, scheduled_at, body, hashtags, project_id, image_file, image_alt,
				article_url, article_title, article_desc, poll_question, poll_options, poll_duration, note, manual, promo_angle)
			SELECT kind, $2, $3, body, hashtags, project_id, image_file, image_alt,
				article_url, article_title, article_desc, poll_question, poll_options, poll_duration,
				'rescheduled from #' || id, true, promo_angle
			FROM posts WHERE id=$1
			RETURNING id`, id, status, at).Scan(&newID); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `UPDATE posts SET
				status = CASE WHEN status IN ('draft','approved','failed') THEN 'skipped' ELSE status END,
				publish_now = false,
				note = left(CASE WHEN note = '' THEN '' ELSE note || ' · ' END || 'moved to ' || $2 || ' as #' || $3::bigint, 1000),
				updated_at = now()
			WHERE id=$1`, id, label, newID)
		return err
	})
	return newID, err
}

func statusStrings(ss []Status) []string {
	out := make([]string, len(ss))
	for i, s := range ss {
		out[i] = string(s)
	}
	return out
}

// DeletePost removes a post that has not been published.
func (s *Store) DeletePost(ctx context.Context, id int64) error {
	tag, err := s.db.Exec(ctx, `DELETE FROM posts WHERE id=$1 AND status <> 'published'`, id)
	if err == nil && tag.RowsAffected() == 0 {
		err = fmt.Errorf("store: post %d not found or already published", id)
	}
	return err
}

func (s *Store) ListQueue(ctx context.Context) ([]*Post, error) {
	return s.queryPosts(ctx, `SELECT `+postCols+` FROM posts WHERE status IN ('draft','approved','failed') ORDER BY scheduled_at`)
}

func (s *Store) ListHistory(ctx context.Context, limit int) ([]*Post, error) {
	return s.queryPosts(ctx, `SELECT `+postCols+` FROM posts WHERE status IN ('published','skipped','expired')
		ORDER BY COALESCE(published_at, updated_at) DESC LIMIT $1`, limit)
}

// ImageLastUsed maps image files to the latest time a queued or published post used them.
func (s *Store) ImageLastUsed(ctx context.Context, files []string) (map[string]time.Time, error) {
	rows, err := s.db.Query(ctx, `SELECT image_file, max(scheduled_at) FROM posts
		WHERE image_file = ANY($1) AND status IN ('draft','approved','published') GROUP BY image_file`, files)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]time.Time{}
	for rows.Next() {
		var f string
		var t time.Time
		if err := rows.Scan(&f, &t); err != nil {
			return nil, err
		}
		out[f] = t
	}
	return out, rows.Err()
}

// PromoAngleLastUsed maps promo angle IDs to the latest time a queued or published post used them.
func (s *Store) PromoAngleLastUsed(ctx context.Context) (map[string]time.Time, error) {
	rows, err := s.db.Query(ctx, `SELECT promo_angle, max(scheduled_at) FROM posts
		WHERE kind='promo' AND promo_angle IS NOT NULL AND status IN ('draft','approved','published') GROUP BY promo_angle`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]time.Time{}
	for rows.Next() {
		var id string
		var t time.Time
		if err := rows.Scan(&id, &t); err != nil {
			return nil, err
		}
		out[id] = t
	}
	return out, rows.Err()
}

func (s *Store) RecentPollQuestions(ctx context.Context, n int) ([]string, error) {
	rows, err := s.db.Query(ctx, `SELECT poll_question FROM posts WHERE kind='poll' AND poll_question <> '' ORDER BY scheduled_at DESC LIMIT $1`, n)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var q string
		if err := rows.Scan(&q); err != nil {
			return nil, err
		}
		out = append(out, q)
	}
	return out, rows.Err()
}

// ---- News de-duplication ----

func (s *Store) SeenNews(ctx context.Context, urls []string) (map[string]bool, error) {
	rows, err := s.db.Query(ctx, `SELECT url FROM news_seen WHERE url = ANY($1)`, urls)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	seen := map[string]bool{}
	for rows.Next() {
		var u string
		if err := rows.Scan(&u); err != nil {
			return nil, err
		}
		seen[u] = true
	}
	return seen, rows.Err()
}

func (s *Store) MarkNewsSeen(ctx context.Context, url string) error {
	_, err := s.db.Exec(ctx, `INSERT INTO news_seen(url) VALUES ($1) ON CONFLICT DO NOTHING`, url)
	return err
}

// ---- Alert throttling ----

// AlertDue records the alert and returns true if it was not sent within `every`.
func (s *Store) AlertDue(ctx context.Context, key string, every time.Duration) (bool, error) {
	tag, err := s.db.Exec(ctx, `
		INSERT INTO alerts_sent(key, sent_at) VALUES ($1, now())
		ON CONFLICT (key) DO UPDATE SET sent_at = now() WHERE alerts_sent.sent_at < now() - $2::interval`,
		key, fmt.Sprintf("%d seconds", int(every.Seconds())))
	return tag.RowsAffected() == 1, err
}

// ResetForTests empties all bot tables. Only tests call it.
func (s *Store) ResetForTests(ctx context.Context) error {
	_, err := s.db.Exec(ctx, `TRUNCATE posts, news_seen, alerts_sent, oauth_states, linkedin_account RESTART IDENTITY`)
	return err
}
