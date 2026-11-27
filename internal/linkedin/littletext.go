package linkedin

import (
	"regexp"
	"strings"
)

// The Posts API reads `commentary` as LinkedIn "Little Text Format". These characters are
// reserved and must be backslash-escaped, otherwise the post can be cut off or rejected.
var reserved = strings.NewReplacer(
	`\`, `\\`, `|`, `\|`, `{`, `\{`, `}`, `\}`, `@`, `\@`, `[`, `\[`, `]`, `\]`,
	`(`, `\(`, `)`, `\)`, `<`, `\<`, `>`, `\>`, `#`, `\#`, `*`, `\*`, `_`, `\_`, `~`, `\~`,
)

// EscapeText escapes plain text for use in commentary.
func EscapeText(s string) string { return reserved.Replace(s) }

var tagClean = regexp.MustCompile(`[^\p{L}\p{N}_]`)

// CleanHashtag turns "#Next.js" or "next js" into "Nextjs"/"nextjs": letters, digits and underscore only.
func CleanHashtag(t string) string {
	return tagClean.ReplaceAllString(strings.TrimPrefix(strings.TrimSpace(t), "#"), "")
}

// Hashtag renders a clickable hashtag in Little Text Format.
func Hashtag(tag string) string {
	tag = CleanHashtag(tag)
	if tag == "" {
		return ""
	}
	// The tag text itself is inside a template, so escape it too (underscores are allowed in tags).
	return `{hashtag|\#|` + EscapeText(tag) + `}`
}

// RenderHashtags renders de-duplicated clickable hashtags separated by spaces.
func RenderHashtags(hashtags []string) string {
	var tags []string
	seen := map[string]bool{}
	for _, t := range hashtags {
		key := strings.ToLower(CleanHashtag(t))
		if key == "" || seen[key] {
			continue
		}
		seen[key] = true
		tags = append(tags, Hashtag(t))
	}
	return strings.Join(tags, " ")
}

// Commentary builds the final commentary: escaped body, then a line of hashtags.
func Commentary(body string, hashtags []string) string {
	out := EscapeText(strings.TrimSpace(body))
	if tags := RenderHashtags(hashtags); tags != "" {
		out += "\n\n" + tags
	}
	return out
}

// MaxCommentary is LinkedIn's limit for post text.
const MaxCommentary = 3000
