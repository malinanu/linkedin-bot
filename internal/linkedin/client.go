// Package linkedin talks to LinkedIn's official OAuth and Posts/Images APIs.
package linkedin

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// Scopes: OpenID Connect for the member ID, w_member_social to post as that member.
const Scopes = "openid profile w_member_social"

type Client struct {
	ClientID     string
	ClientSecret string
	RedirectURL  string
	APIVersion   string // YYYYMM

	HTTP     *http.Client
	AuthBase string // https://www.linkedin.com
	APIBase  string // https://api.linkedin.com
}

func New(clientID, clientSecret, redirectURL, apiVersion string) *Client {
	return &Client{
		ClientID: clientID, ClientSecret: clientSecret, RedirectURL: redirectURL, APIVersion: apiVersion,
		HTTP:     &http.Client{Timeout: 60 * time.Second},
		AuthBase: "https://www.linkedin.com", APIBase: "https://api.linkedin.com",
	}
}

// APIError carries LinkedIn's status and message.
type APIError struct {
	Status int
	Body   string
}

func (e *APIError) Error() string {
	return fmt.Sprintf("linkedin: HTTP %d: %s", e.Status, strings.TrimSpace(e.Body))
}

// IsAuthError reports a revoked or expired token: the member must reconnect.
func IsAuthError(err error) bool {
	var ae *APIError
	return errors.As(err, &ae) && ae.Status == http.StatusUnauthorized
}

// Retryable reports errors worth another attempt (rate limits, LinkedIn-side failures, network).
func Retryable(err error) bool {
	var ae *APIError
	if errors.As(err, &ae) {
		return ae.Status == http.StatusTooManyRequests || ae.Status >= 500
	}
	return err != nil
}

func (c *Client) AuthURL(state string) string {
	q := url.Values{
		"response_type": {"code"},
		"client_id":     {c.ClientID},
		"redirect_uri":  {c.RedirectURL},
		"state":         {state},
		"scope":         {Scopes},
	}
	return c.AuthBase + "/oauth/v2/authorization?" + q.Encode()
}

type Token struct {
	AccessToken string
	ExpiresAt   time.Time
	Scope       string
}

func (c *Client) Exchange(ctx context.Context, code string) (*Token, error) {
	form := url.Values{
		"grant_type":    {"authorization_code"},
		"code":          {code},
		"redirect_uri":  {c.RedirectURL},
		"client_id":     {c.ClientID},
		"client_secret": {c.ClientSecret},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.AuthBase+"/oauth/v2/accessToken", strings.NewReader(form.Encode()))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	var out struct {
		AccessToken string `json:"access_token"`
		ExpiresIn   int64  `json:"expires_in"`
		Scope       string `json:"scope"`
	}
	if _, err := c.do(req, &out); err != nil {
		return nil, err
	}
	if out.AccessToken == "" {
		return nil, errors.New("linkedin: token response had no access_token")
	}
	return &Token{AccessToken: out.AccessToken, ExpiresAt: time.Now().Add(time.Duration(out.ExpiresIn) * time.Second), Scope: out.Scope}, nil
}

type Member struct {
	URN  string // urn:li:person:{sub}
	Name string
}

func (c *Client) Me(ctx context.Context, token string) (*Member, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.APIBase+"/v2/userinfo", nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	var out struct {
		Sub  string `json:"sub"`
		Name string `json:"name"`
	}
	if _, err := c.do(req, &out); err != nil {
		return nil, err
	}
	if out.Sub == "" {
		return nil, errors.New("linkedin: userinfo had no sub")
	}
	return &Member{URN: "urn:li:person:" + out.Sub, Name: out.Name}, nil
}

// UploadImage registers an image for the member and uploads its bytes. It returns the image URN.
func (c *Client) UploadImage(ctx context.Context, token, ownerURN string, data []byte) (string, error) {
	body := map[string]any{"initializeUploadRequest": map[string]any{"owner": ownerURN}}
	req, err := c.restRequest(ctx, http.MethodPost, "/rest/images?action=initializeUpload", token, body)
	if err != nil {
		return "", err
	}
	var init struct {
		Value struct {
			UploadURL string `json:"uploadUrl"`
			Image     string `json:"image"`
		} `json:"value"`
	}
	if _, err := c.do(req, &init); err != nil {
		return "", fmt.Errorf("initializeUpload: %w", err)
	}
	if init.Value.UploadURL == "" || init.Value.Image == "" {
		return "", errors.New("linkedin: initializeUpload returned no uploadUrl/image")
	}
	put, err := http.NewRequestWithContext(ctx, http.MethodPut, init.Value.UploadURL, bytes.NewReader(data))
	if err != nil {
		return "", err
	}
	put.Header.Set("Authorization", "Bearer "+token)
	put.Header.Set("Content-Type", "application/octet-stream")
	if _, err := c.do(put, nil); err != nil {
		return "", fmt.Errorf("image upload: %w", err)
	}
	return init.Value.Image, nil
}

// Content is one of Media, Article or Poll (or none for a text post).
type Content struct {
	Media   *Media   `json:"media,omitempty"`
	Article *Article `json:"article,omitempty"`
	Poll    *Poll    `json:"poll,omitempty"`
}

type Media struct {
	ID      string `json:"id"`
	Title   string `json:"title,omitempty"`
	AltText string `json:"altText,omitempty"`
}

type Article struct {
	Source      string `json:"source"`
	Title       string `json:"title"`
	Description string `json:"description,omitempty"`
}

type Poll struct {
	Question string       `json:"question"`
	Options  []PollOption `json:"options"`
	Settings PollSettings `json:"settings"`
}

type PollOption struct {
	Text string `json:"text"`
}

type PollSettings struct {
	Duration string `json:"duration"` // ONE_DAY | THREE_DAYS | SEVEN_DAYS | FOURTEEN_DAYS
}

// CreatePost publishes an organic, public post and returns its URN.
func (c *Client) CreatePost(ctx context.Context, token, authorURN, commentary string, content *Content) (string, error) {
	body := map[string]any{
		"author":     authorURN,
		"commentary": commentary,
		"visibility": "PUBLIC",
		"distribution": map[string]any{
			"feedDistribution":               "MAIN_FEED",
			"targetEntities":                 []any{},
			"thirdPartyDistributionChannels": []any{},
		},
		"lifecycleState":            "PUBLISHED",
		"isReshareDisabledByAuthor": false,
	}
	if content != nil && (content.Media != nil || content.Article != nil || content.Poll != nil) {
		body["content"] = content
	}
	req, err := c.restRequest(ctx, http.MethodPost, "/rest/posts", token, body)
	if err != nil {
		return "", err
	}
	resp, err := c.do(req, nil)
	if err != nil {
		return "", err
	}
	urn := resp.Header.Get("x-restli-id")
	if urn == "" {
		urn = resp.Header.Get("X-LinkedIn-Id")
	}
	return urn, nil
}

func (c *Client) restRequest(ctx context.Context, method, path, token string, body any) (*http.Request, error) {
	var r io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return nil, err
		}
		r = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.APIBase+path, r)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("LinkedIn-Version", c.APIVersion)
	req.Header.Set("X-Restli-Protocol-Version", "2.0.0")
	req.Header.Set("Content-Type", "application/json")
	return req, nil
}

func (c *Client) do(req *http.Request, out any) (*http.Response, error) {
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return resp, &APIError{Status: resp.StatusCode, Body: string(data)}
	}
	if out != nil && len(data) > 0 {
		if err := json.Unmarshal(data, out); err != nil {
			return resp, fmt.Errorf("linkedin: decode response: %w", err)
		}
	}
	return resp, nil
}

// PostURL links to a published post in the LinkedIn feed.
func PostURL(urn string) string {
	if urn == "" {
		return ""
	}
	return "https://www.linkedin.com/feed/update/" + urn + "/"
}
