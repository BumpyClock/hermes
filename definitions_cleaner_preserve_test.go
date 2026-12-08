package hermes

import (
	"context"
	"strings"
	"testing"
)

func TestDefinitionsCleanerPreserveKeepsRenamedHeadingsAndContainedFigures(t *testing.T) {
	s, _ := localDefinitions(t, `schema: 1
site: preserved-elements
hosts: [93.184.216.34]
content:
  groups: [[article]]
  preserve: [h1.keep, figure.keep]
  default_cleaner: true
`)
	r, err := New(WithDefinitions(s)).ParseHTML(context.Background(), `<article><h1>First</h1><h1 class="keep">Kept heading</h1><h1>Third</h1><p>The article body has enough reporting to survive the default cleaner.</p><div><figure class="keep"><img src="/photo.jpg"></figure></div><div><a href="/archive">More stories from the archive</a><figure class="keep"><img src="/linked.jpg"></figure></div></article>`, "https://93.184.216.34/story")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"<h1>Kept heading</h1>", "photo.jpg", "linked.jpg"} {
		if !strings.Contains(r.Content, want) {
			t.Errorf("preserved element missing %q: %s", want, r.Content)
		}
	}
}
