package hermes

import (
	"context"
	"strings"
	"testing"
)

// A publisher controls href, src and alt. None of them may close its own
// Markdown link and open a second one with a destination the sanitizer never saw.
func TestMarkdownLinkAndImageAttributesCannotInjectLinks(t *testing.T) {
	prose := strings.Repeat("<p>This paragraph gives the extractor enough article prose to keep the body with confidence.</p>", 12)
	cases := []struct {
		name     string
		fragment string
		want     string
	}{
		{
			name:     "link destination with a closing parenthesis",
			fragment: `<a href="https://example.com/a)[click](javascript:alert(1)">label</a>`,
			want:     `[label](https://example.com/a%29[click]%28javascript:alert%281%29)`,
		},
		{
			name:     "image source with a closing parenthesis",
			fragment: `<img src="https://example.com/i.png)[click](javascript:alert(1)" alt="pic">`,
			want:     `![pic](https://example.com/i.png%29[click]%28javascript:alert%281%29)`,
		},
		{
			name:     "image alt text that closes the label",
			fragment: `<img src="https://example.com/i.png" alt="a](https://example.com/x) [click](javascript:alert(1)) ![b">`,
			want:     `![a\](https://example.com/x) \[click\](javascript:alert(1)) !\[b](https://example.com/i.png)`,
		},
		{
			name:     "destination ending in a backslash",
			fragment: `<a href="https://example.com/a\">label</a>`,
			want:     `[label](https://example.com/a%5C)`,
		},
		{
			name:     "balanced parentheses stay a working link",
			fragment: `<a href="https://en.wikipedia.org/wiki/Go_(programming_language)">Go</a>`,
			want:     `[Go](https://en.wikipedia.org/wiki/Go_%28programming_language%29)`,
		},
	}
	client := New(WithContentType("markdown"))
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			html := `<html><head><title>T</title></head><body><article><h1>Title here</h1>` + prose +
				`<p>See ` + test.fragment + ` for more.</p>` + prose + `</article></body></html>`
			result, err := client.ParseHTML(context.Background(), html, "https://93.184.216.34/post")
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(result.Content, test.want) {
				t.Fatalf("content does not contain %q:\n%s", test.want, lineWith(result.Content, "See "))
			}
		})
	}
}

func lineWith(content, marker string) string {
	for _, line := range strings.Split(content, "\n") {
		if strings.Contains(line, marker) {
			return line
		}
	}
	return content
}
