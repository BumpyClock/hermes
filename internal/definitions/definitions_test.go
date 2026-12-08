package definitions

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/net/html"
)

func TestDirectoryNumericalLimits(t *testing.T) {
	for _, kind := range []string{"files", "total bytes"} {
		t.Run(kind, func(t *testing.T) {
			dir := t.TempDir()
			count := MaxFiles + 1
			if kind == "total bytes" {
				count = MaxTotalBytes/MaxFileBytes + 1
			}
			for i := 0; i < count; i++ {
				source := strings.Replace(strings.Replace(valid, "site: test", fmt.Sprintf("site: test%d", i), 1), "example.com", fmt.Sprintf("site%d.example.com", i), 1)
				if kind == "total bytes" {
					source += "#" + strings.Repeat(" ", MaxFileBytes-len(source)-1)
				}
				write(t, dir, fmt.Sprintf("%04d.yaml", i), source)
			}
			s, err := LoadDirectory(dir)
			if s != nil || err == nil {
				t.Fatalf("accepted excessive %s", kind)
			}
		})
	}
}

func TestUnreadableSourceCause(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "site.yaml")
	write(t, dir, "site.yaml", valid)
	if err := os.Chmod(path, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(path, 0600) })
	if _, err := os.ReadFile(path); err == nil { //nolint:gosec // The path is inside the test's temporary directory.
		t.Skip("mode 0 does not deny reads here, for example as root or on Windows")
	}
	s, err := LoadDirectory(dir)
	if s != nil || !errors.Is(err, os.ErrPermission) {
		t.Fatalf("expected unreadable cause: %v", err)
	}
}

func TestSyntaxCause(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, "site.yaml", "schema: 1\nhosts: [unterminated\n")
	_, err := LoadDirectory(dir)
	var diagnostic *Error
	if !errors.As(err, &diagnostic) || diagnostic.Line == 0 || diagnostic.Unwrap() == nil {
		t.Fatalf("syntax diagnostic: %#v", diagnostic)
	}
}

const valid = `schema: 1
site: test
hosts: [example.com]
metadata:
  title:
    - text: h1
content:
  groups: [[article]]
`

func write(t *testing.T, dir, name, data string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
}

func TestLoadRejectsAtomically(t *testing.T) {
	// first is valid and shares no site or host with valid, so z.yaml fails only for its own defect.
	first := strings.Replace(strings.Replace(valid, "site: test", "site: first", 1), "example.com", "first.example.org", 1)
	if _, err := LoadFiles(map[string][]byte{"a.yaml": []byte(first), "z.yaml": []byte(valid)}); err != nil {
		t.Fatalf("baseline pair rejected: %v", err)
	}
	tests := map[string]struct {
		input, field string
		// cause is the package's message; empty when the message comes from a dependency.
		cause string
	}{
		"empty":                   {"", "", "EOF"},
		"null":                    {"null", "", "expected mapping"},
		"unknown":                 {valid + "transforms: []\n", "transforms", "unsupported field"},
		"unsupported capability":  {valid + "capabilities: [scalar.transforms]\n", "capabilities", "unsupported field"},
		"duplicate":               {valid + "site: other\n", "site", "duplicate key"},
		"wrong version type":      {strings.Replace(valid, "schema: 1", "schema: \"1\"", 1), "schema", "unsupported schema; expected integer 1"},
		"unsupported schema":      {strings.Replace(valid, "schema: 1", "schema: 2", 1), "schema", "unsupported schema; expected integer 1"},
		"wrong host type":         {strings.Replace(valid, "[example.com]", "[42]", 1), "hosts", "expected nonempty string"},
		"bad host":                {strings.Replace(valid, "example.com", "foo.*.com", 1), "hosts", "expected DNS hostname or explicit *.hostname"},
		"selector":                {strings.Replace(valid, "[[article]]", "[['[']]", 1), "content.groups", ""},
		"scalar content":          {strings.Replace(valid, "[[article]]", "[article]", 1), "content.groups", "expected nonempty sequence"},
		"metadata tuple":          {strings.Replace(valid, "- text: h1", "- [h1, text]", 1), "metadata.title", "expected mapping"},
		"multiple metadata kinds": {strings.Replace(valid, "- text: h1", "- text: h1\n      attribute: {selector: h1, name: title}", 1), "metadata.title", "expected exactly one text, attribute, or text_capture alternative"},
		"bad attribute":           {strings.Replace(valid, "- text: h1", "- attribute: {selector: h1, name: 'bad name'}", 1), "metadata.title.attribute.name", "invalid attribute name"},
		"missing attribute":       {strings.Replace(valid, "- text: h1", "- attribute: {selector: h1}", 1), "metadata.title.attribute.name", "required field"},
		"legacy option":           {valid + "  disableDefaultCleaner: true\n", "content.disableDefaultCleaner", "unsupported field"},
		"wrong cleaner type":      {valid + "  default_cleaner: 'false'\n", "content.default_cleaner", "expected true or false"},
		"unsupported operation":   {valid + "  transforms: []\n", "content.transforms", "expected nonempty sequence"},
		"multiple documents":      {valid + "---\n" + valid, "", "expected exactly one YAML document"},
		"anchor":                  {strings.Replace(valid, "[example.com]", "&hosts [example.com]", 1), "hosts", "anchors and aliases are unsupported"},
		"long scalar":             {strings.Replace(valid, "example.com", strings.Repeat("a", MaxStringBytes+1), 1), "hosts", "scalar byte limit exceeded"},
		"too many items":          {strings.Replace(valid, "[example.com]", "["+strings.Repeat("example.com,", MaxListItems)+"example.com]", 1), "hosts", "list item limit exceeded"},
		"too many bytes":          {strings.Repeat("# padding\n", MaxFileBytes/10+1), "", fmt.Sprintf("definition byte limit exceeded (file %d, total %d)", MaxFileBytes, MaxTotalBytes)},
	}
	for name, test := range tests {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			write(t, dir, "a.yaml", first)
			write(t, dir, "z.yaml", test.input)
			s, err := LoadDirectory(dir)
			var diagnostic *Error
			if s != nil || !errors.As(err, &diagnostic) || filepath.Base(diagnostic.Source) != "z.yaml" || diagnostic.Err == nil {
				t.Fatalf("snapshot=%v error=%v", s, err)
			}
			if diagnostic.Field != test.field || (test.cause != "" && diagnostic.Err.Error() != test.cause) {
				t.Fatalf("field %q cause %q, want field %q cause %q", diagnostic.Field, diagnostic.Err, test.field, test.cause)
			}
		})
	}
}

func TestSourcesAndConflicts(t *testing.T) {
	for _, kind := range []string{"missing", "empty", "directory", "symlink", "conflict", "www conflict", "wildcard conflict", "duplicate site"} {
		t.Run(kind, func(t *testing.T) {
			dir := t.TempDir()
			switch kind {
			case "missing":
				dir = filepath.Join(dir, "absent")
			case "directory":
				if err := os.Mkdir(filepath.Join(dir, "bad.yaml"), 0700); err != nil {
					t.Fatal(err)
				}
			case "symlink":
				write(t, dir, "source", valid)
				if err := os.Symlink(filepath.Join(dir, "source"), filepath.Join(dir, "bad.yaml")); err != nil {
					t.Fatal(err)
				}
			case "conflict", "www conflict", "wildcard conflict", "duplicate site":
				first, second := valid, strings.Replace(valid, "site: test", "site: second", 1)
				switch kind {
				case "www conflict":
					second = strings.Replace(second, "example.com", "WWW.EXAMPLE.COM", 1)
				case "wildcard conflict":
					first = strings.Replace(first, "example.com", "'*.example.com'", 1)
					second = strings.Replace(second, "example.com", "'*.example.com'", 1)
				case "duplicate site":
					second = strings.Replace(valid, "example.com", "other.com", 1)
				}
				write(t, dir, "a.yaml", first)
				write(t, dir, "b.yaml", second)
			}
			if s, err := LoadDirectory(dir); s != nil || err == nil {
				t.Fatalf("snapshot=%v err=%v", s, err)
			}
		})
	}
}

func TestMatching(t *testing.T) {
	dir := t.TempDir()
	for name, hosts := range map[string]string{"exact": "[example.com]", "wild": "['*.example.com']", "deep": "['*.news.example.com']", "specific": "[a.news.example.com]"} {
		write(t, dir, name+".yaml", strings.Replace(strings.Replace(valid, "site: test", "site: "+name, 1), "[example.com]", hosts, 1))
	}
	s, err := LoadDirectory(dir)
	if err != nil {
		t.Fatal(err)
	}
	for host, want := range map[string]string{"EXAMPLE.COM": "exact", "www.example.com": "exact", "a.example.com": "wild", "x.y.example.com": "wild", "news.example.com": "wild", "b.news.example.com": "deep", "a.news.example.com": "specific", "www.a.news.example.com": "specific", "badexample.com": "", "example.net": ""} {
		got := s.Match(host)
		if want == "" {
			if got != nil {
				t.Errorf("%s matched", host)
			}
			continue
		}
		if got == nil || got.Domain != want {
			t.Fatalf("%s: %v want %s", host, got, want)
		}
	}
}

func TestMetadataAttributeNameIsLowercased(t *testing.T) {
	s, err := LoadFiles(map[string][]byte{"site.yaml": []byte(strings.Replace(valid, "- text: h1", "- attribute: {selector: h1, name: Data-Title}", 1))})
	if err != nil {
		t.Fatal(err)
	}
	if got := s.Match("example.com").Title.Selectors[0].Attribute; got != "data-title" {
		t.Fatalf("attribute name %q, want data-title to match parsed HTML", got)
	}
}

func TestMetadataErrorOrder(t *testing.T) {
	for want, fields := range map[string]string{
		"metadata.title":  "  lead_image_url: x\n  author: x\n  title: x\n",
		"metadata.author": "  lead_image_url: x\n  author: x\n",
	} {
		dir := t.TempDir()
		write(t, dir, "site.yaml", "schema: 1\nsite: test\nhosts: [example.com]\nmetadata:\n"+fields+"content:\n  groups: [[article]]\n")
		_, err := LoadDirectory(dir)
		var e *Error
		if !errors.As(err, &e) || e.Field != want {
			t.Fatalf("want %s error: %v", want, err)
		}
	}
}

func TestContextAndStructuralLimits(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, "bad.yaml", valid+"  default_cleaner: invalid\n")
	_, err := LoadDirectory(dir)
	var e *Error
	if !errors.As(err, &e) || e.Site != "test" || e.Field != "content.default_cleaner" || e.Line == 0 || e.Column == 0 {
		t.Fatalf("missing context: %#v", e)
	}
	for _, input := range []string{
		strings.Repeat("[", MaxDepth+1) + "x" + strings.Repeat("]", MaxDepth+1),
		"[" + strings.Repeat("["+strings.Repeat("x,", 100)+"x],", 100) + "x]",
	} {
		write(t, dir, "bad.yaml", input)
		// Both roots are sequences, so any other cause would mean the limit did not fire first.
		_, err = LoadDirectory(dir)
		if !errors.As(err, &e) || e.Err.Error() != "YAML structural limit exceeded" {
			t.Fatalf("excessive structure error: %v", err)
		}
	}
}

func TestRequiredJSONValueRejectsBlankResult(t *testing.T) {
	node := &html.Node{Type: html.ElementNode, Data: "div", Attr: []html.Attribute{{Key: "data-props", Val: `{"src":"   "}`}}}
	for _, required := range []bool{true, false} {
		source := jsonValueSource{input: attributeInput{name: "data-props", required: required}, path: []jsonPathSegment{{field: "src"}}}
		value, ok, err := source.read(&execution{ctx: context.Background(), remaining: MaxTransformWork}, node)
		if required && (ok || err == nil || err.Error() != "required JSON value: JSON path result is empty") {
			t.Fatalf("required blank result = %q, %v, %v", value, ok, err)
		}
		// Only required values must be nonblank; an optional blank string is still a value.
		if !required && (value != "   " || !ok || err != nil) {
			t.Fatalf("optional blank result = %q, %v, %v", value, ok, err)
		}
	}
}
