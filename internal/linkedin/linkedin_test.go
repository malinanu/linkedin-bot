package linkedin

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestEscapeAndHashtags(t *testing.T) {
	got := Commentary("Built with Go (Gin) & Next.js_15 #fast @team [beta] *bold* ~x~ <tag> a|b {c} \\", []string{"#Go", "Next.js", "go", "  "})
	want := `Built with Go \(Gin\) & Next.js\_15 \#fast \@team \[beta\] \*bold\* \~x\~ \<tag\> a\|b \{c\} \\` +
		"\n\n" + `{hashtag|\#|Go} {hashtag|\#|Nextjs}`
	if got != want {
		t.Fatalf("got  %q\nwant %q", got, want)
	}
	if h := Hashtag("Sri_Lanka"); h != `{hashtag|\#|Sri\_Lanka}` {
		t.Fatalf("underscore tag: %q", h)
	}
}

func TestImageUploadAndPost(t *testing.T) {
	var uploaded []byte
	var posted map[string]any
	mux := http.NewServeMux()
	var srv *httptest.Server
	mux.HandleFunc("POST /rest/images", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("action") != "initializeUpload" || r.Header.Get("LinkedIn-Version") != "202609" ||
			r.Header.Get("X-Restli-Protocol-Version") != "2.0.0" || r.Header.Get("Authorization") != "Bearer tok" {
			http.Error(w, "bad headers", 400)
			return
		}
		var body struct {
			Req struct{ Owner string } `json:"initializeUploadRequest"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		if body.Req.Owner != "urn:li:person:abc" {
			http.Error(w, "bad owner", 400)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"value": map[string]any{"uploadUrl": srv.URL + "/upload/1", "image": "urn:li:image:XYZ"}})
	})
	mux.HandleFunc("PUT /upload/1", func(w http.ResponseWriter, r *http.Request) {
		uploaded, _ = io.ReadAll(r.Body)
		w.WriteHeader(201)
	})
	mux.HandleFunc("POST /rest/posts", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&posted)
		w.Header().Set("x-restli-id", "urn:li:share:123")
		w.WriteHeader(201)
	})
	srv = httptest.NewServer(mux)
	defer srv.Close()

	c := New("id", "secret", "https://bot/oauth/callback", "202609")
	c.APIBase = srv.URL
	ctx := context.Background()
	img, err := c.UploadImage(ctx, "tok", "urn:li:person:abc", []byte("JPEGDATA"))
	if err != nil || img != "urn:li:image:XYZ" || string(uploaded) != "JPEGDATA" {
		t.Fatalf("upload: img=%q err=%v data=%q", img, err, uploaded)
	}
	urn, err := c.CreatePost(ctx, "tok", "urn:li:person:abc", "hello", &Content{Media: &Media{ID: img, AltText: "alt"}})
	if err != nil || urn != "urn:li:share:123" {
		t.Fatalf("post: urn=%q err=%v", urn, err)
	}
	media := posted["content"].(map[string]any)["media"].(map[string]any)
	if posted["author"] != "urn:li:person:abc" || posted["visibility"] != "PUBLIC" || posted["lifecycleState"] != "PUBLISHED" || media["id"] != "urn:li:image:XYZ" {
		t.Fatalf("unexpected body: %v", posted)
	}

	// Poll body shape
	_, err = c.CreatePost(ctx, "tok", "urn:li:person:abc", "q", &Content{Poll: &Poll{Question: "Tabs or spaces?", Options: []PollOption{{"Tabs"}, {"Spaces"}}, Settings: PollSettings{Duration: "THREE_DAYS"}}})
	if err != nil {
		t.Fatal(err)
	}
	poll := posted["content"].(map[string]any)["poll"].(map[string]any)
	if poll["question"] != "Tabs or spaces?" || poll["settings"].(map[string]any)["duration"] != "THREE_DAYS" || len(poll["options"].([]any)) != 2 {
		t.Fatalf("poll body: %v", poll)
	}
	// Text-only post has no content key
	posted = nil
	_, _ = c.CreatePost(ctx, "tok", "urn:li:person:abc", "text", nil)
	if _, ok := posted["content"]; ok {
		t.Fatal("text post should not send content")
	}
}

func TestErrorsClassified(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Header.Get("Authorization") {
		case "Bearer expired":
			http.Error(w, `{"message":"Expired"}`, 401)
		case "Bearer limited":
			http.Error(w, "slow down", 429)
		default:
			http.Error(w, "bad", 422)
		}
	}))
	defer srv.Close()
	c := New("id", "s", "r", "202609")
	c.APIBase = srv.URL
	_, err := c.CreatePost(context.Background(), "expired", "a", "x", nil)
	if !IsAuthError(err) {
		t.Fatalf("want auth error, got %v", err)
	}
	_, err = c.CreatePost(context.Background(), "limited", "a", "x", nil)
	if !Retryable(err) || IsAuthError(err) {
		t.Fatalf("429 should be retryable: %v", err)
	}
	_, err = c.CreatePost(context.Background(), "other", "a", "x", nil)
	if Retryable(err) || !strings.Contains(err.Error(), "422") {
		t.Fatalf("422 should be final: %v", err)
	}
}

func TestAuthURL(t *testing.T) {
	c := New("cid", "s", "https://bot.example/oauth/callback", "202609")
	u := c.AuthURL("st8")
	for _, part := range []string{"client_id=cid", "state=st8", "scope=openid+profile+w_member_social", "redirect_uri=https%3A%2F%2Fbot.example%2Foauth%2Fcallback"} {
		if !strings.Contains(u, part) {
			t.Fatalf("auth url %s missing %s", u, part)
		}
	}
}
