package clipboard

import (
	"errors"
	"strings"
	"testing"
)

func TestClipboardTransformsAllVariants(t *testing.T) {
	// 1. Strip tracking URL params while preserving real params and fragment.
	gotURL, err := ApplyTransform(TransformStripTrackingURL, "https://example.com/post?id=42&utm_source=twitter&fbclid=abc#section")
	if err != nil {
		t.Fatalf("strip url failed: %v", err)
	}
	if gotURL != "https://example.com/post?id=42#section" {
		t.Fatalf("stripped URL = %q", gotURL)
	}

	// 2. JSON Pretty & Minify, and rejection of non-JSON.
	pretty, err := ApplyTransform(TransformJSONPretty, `{"b":1,"a":"中文"}`)
	if err != nil || !strings.Contains(pretty, "\n  \"a\": \"中文\"") {
		t.Fatalf("json pretty = %q err=%v", pretty, err)
	}
	mini, err := ApplyTransform(TransformJSONMinify, pretty)
	if err != nil || mini != `{"b":1,"a":"中文"}` {
		t.Fatalf("json minify = %q err=%v", mini, err)
	}
	if _, err := ApplyTransform(TransformJSONPretty, "{not json}"); !errors.Is(err, ErrInvalidTransformInput) {
		t.Fatalf("expected ErrInvalidTransformInput, got %v", err)
	}

	// 3. Strip ANSI.
	ansiIn := "\x1b[31mERROR\x1b[0m: \x1b]8;;https://example.com\x07link\x1b]8;;\x07 ok"
	ansiOut, err := ApplyTransform(TransformStripANSI, ansiIn)
	if err != nil || ansiOut != "ERROR: link ok" {
		t.Fatalf("strip ansi = %q err=%v", ansiOut, err)
	}

	// 4. Dedent + Single-Line Join.
	indented := "    func f() {\n\n        return 1\n    }"
	dedented, err := ApplyTransform(TransformDedent, indented)
	if err != nil || dedented != "func f() {\n\n    return 1\n}" {
		t.Fatalf("dedent = %q err=%v", dedented, err)
	}
	joined, err := ApplyTransform(TransformSingleLineJoin, "hello\n   world\r\n\t!")
	if err != nil || joined != "hello world !" {
		t.Fatalf("single_line_join = %q err=%v", joined, err)
	}

	// 5. Markdown Link (single URL and title+URL).
	md1, err := ApplyTransform(TransformMarkdownLink, "https://go.dev/doc")
	if err != nil || md1 != "[go.dev/doc](https://go.dev/doc)" {
		t.Fatalf("md1 = %q err=%v", md1, err)
	}
	md2, err := ApplyTransform(TransformMarkdownLink, "Go Docs\nhttps://go.dev/doc")
	if err != nil || md2 != "[Go Docs](https://go.dev/doc)" {
		t.Fatalf("md2 = %q err=%v", md2, err)
	}

	// ApplicableTransforms picks accurate subset.
	if app := ApplicableTransforms("https://example.com?utm_source=x"); len(app) != 2 || app[0] != TransformStripTrackingURL {
		t.Fatalf("unexpected URL applicable transforms: %v", app)
	}
}
