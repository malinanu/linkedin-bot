package content

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestValidatePoll(t *testing.T) {
	cases := []struct {
		q    string
		opts []string
		ok   bool
	}{
		{"Tabs or spaces?", []string{"Tabs", "Spaces"}, true},
		{strings.Repeat("x", 141), []string{"a", "b"}, false},
		{"Q?", []string{"only one"}, false},
		{"Q?", []string{"a", "b", "c", "d", "e"}, false},
		{"Q?", []string{"a", strings.Repeat("y", 31)}, false},
		{"Q?", []string{"Same", "same"}, false},
	}
	for _, c := range cases {
		if err := ValidatePoll(c.q, c.opts); (err == nil) != c.ok {
			t.Errorf("ValidatePoll(%q, %v) = %v", c.q, c.opts, err)
		}
	}
}

type scriptLLM struct{ reply string }

func (s scriptLLM) CompleteJSON(_ context.Context, _, prompt string, out any, validate func() error) error {
	if err := json.Unmarshal([]byte(s.reply), out); err != nil {
		return err
	}
	return validate()
}

func TestProjectPostRejectsURLsAndPlaceholders(t *testing.T) {
	w := &Writer{LLM: scriptLLM{`{"text":"See https://x.io","hashtags":["Go","SaaS","Dev"]}`}}
	if _, err := w.ProjectPost(context.Background(), Project{Name: "X", Description: "d"}); err == nil {
		t.Fatal("URL in text should be rejected")
	}
	w = &Writer{LLM: scriptLLM{`{"text":"Fine post","hashtags":["Go","SaaS","Dev"]}`}, DefaultHashtags: []string{"3logiq"}}
	d, err := w.ProjectPost(context.Background(), Project{Name: "X", Description: "d"})
	if err != nil || len(d.Hashtags) != 4 {
		t.Fatalf("d=%+v err=%v", d, err)
	}
}

func TestNewsPostNothingSuitable(t *testing.T) {
	w := &Writer{LLM: scriptLLM{`{"choice":-1}`}}
	_, err := w.NewsPost(context.Background(), []NewsItem{{Title: "x", URL: "u"}})
	if err != ErrNothingSuitable {
		t.Fatalf("want ErrNothingSuitable, got %v", err)
	}
}

func TestLoadShippedProjects(t *testing.T) {
	ps, err := LoadProjects("../../data/projects.json")
	if err != nil {
		t.Fatal(err)
	}
	if len(ps) == 0 {
		t.Fatal("no projects shipped")
	}
	for _, p := range ps {
		if strings.Contains(p.Description, "[ADD") || p.Image == "" {
			t.Errorf("%s: placeholder or missing image", p.ID)
			continue
		}
		// A missing cover would make the bot fail to draft that project's post.
		if _, err := os.Stat(filepath.Join("../../data/images", p.Image)); err != nil {
			t.Errorf("%s: image %s not found in data/images", p.ID, p.Image)
		}
	}
}
