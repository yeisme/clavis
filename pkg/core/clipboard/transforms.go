package clipboard

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strings"
)

// TransformID identifies a built-in pure text transform applied before copying/pasting.
type TransformID string

const (
	TransformStripTrackingURL TransformID = "strip_tracking_url"
	TransformJSONPretty       TransformID = "json_pretty"
	TransformJSONMinify       TransformID = "json_minify"
	TransformStripANSI        TransformID = "strip_ansi"
	TransformDedent           TransformID = "dedent"
	TransformSingleLineJoin   TransformID = "single_line_join"
	TransformMarkdownLink     TransformID = "markdown_link"
)

// TransformSpec describes a displayable clipboard transform.
type TransformSpec struct {
	ID      TransformID
	LabelZH string
	LabelEN string
}

var (
	// ErrInvalidTransformInput indicates input text cannot safely accept the requested transform.
	ErrInvalidTransformInput = errors.New("clipboard: input does not match transform requirements")

	ansiEscapePattern = regexp.MustCompile(`\x1b(?:\[[0-?]*[ -/]*[@-~]|\][^\x07\x1b]*(?:\x07|\x1b\\)|[@-Z\\-_])`)

	trackingParamPrefixes = []string{
		"utm_",
		"hsa_",
		"oly_",
		"_hs",
		"mtm_",
		"pk_",
		"mc_",
	}
	trackingExactParams = map[string]bool{
		"fbclid":       true,
		"gclid":        true,
		"dclid":        true,
		"gbraid":       true,
		"wbraid":       true,
		"igshid":       true,
		"mc_cid":       true,
		"mc_eid":       true,
		"ref":          true,
		"ref_src":      true,
		"spm":          true,
		"si":           true,
		"yclid":        true,
		"msclkid":      true,
		"_hsenc":       true,
		"_hsmi":        true,
		"mkt_tok":      true,
		"vero_id":      true,
		"share_source": true,
		"vd_source":    true,
		"guccounter":   true,
	}
)

// LooksLikeJSON reports whether s parses cleanly as a JSON object or array.
func LooksLikeJSON(s string) bool {
	trimmed := strings.TrimSpace(s)
	if len(trimmed) < 2 {
		return false
	}
	if (trimmed[0] != '{' || trimmed[len(trimmed)-1] != '}') &&
		(trimmed[0] != '[' || trimmed[len(trimmed)-1] != ']') {
		return false
	}
	return json.Valid([]byte(trimmed))
}

// HasANSIEscapes reports whether s contains ANSI/VT100 terminal escape sequences.
func HasANSIEscapes(s string) bool {
	return strings.IndexByte(s, '\x1b') >= 0 && ansiEscapePattern.MatchString(s)
}

func isTrackingQueryKey(key string) bool {
	lower := strings.ToLower(strings.TrimSpace(key))
	if lower == "" {
		return false
	}
	if trackingExactParams[lower] {
		return true
	}
	for _, prefix := range trackingParamPrefixes {
		if strings.HasPrefix(lower, prefix) {
			return true
		}
	}
	return false
}

// ApplicableTransforms returns transform IDs relevant to input in deterministic menu order.
func ApplicableTransforms(input string) []TransformID {
	trimmed := strings.TrimSpace(input)
	if trimmed == "" {
		return nil
	}
	var out []TransformID
	if parsed, err := url.Parse(trimmed); err == nil &&
		(strings.EqualFold(parsed.Scheme, "http") || strings.EqualFold(parsed.Scheme, "https")) &&
		parsed.Host != "" && !strings.ContainsAny(trimmed, " \t\r\n") {
		out = append(out, TransformStripTrackingURL, TransformMarkdownLink)
	}
	if LooksLikeJSON(trimmed) {
		out = append(out, TransformJSONPretty, TransformJSONMinify)
	}
	if HasANSIEscapes(input) {
		out = append(out, TransformStripANSI)
	}
	if strings.ContainsAny(input, "\r\n") {
		out = append(out, TransformDedent, TransformSingleLineJoin)
	}
	return out
}

// ApplyTransform transforms input according to id, returning an error if invalid.
func ApplyTransform(id TransformID, input string) (string, error) {
	switch id {
	case TransformStripTrackingURL:
		return stripTrackingURL(input)
	case TransformJSONPretty:
		trimmed := strings.TrimSpace(input)
		if !LooksLikeJSON(trimmed) {
			return "", fmt.Errorf("%w: not valid JSON", ErrInvalidTransformInput)
		}
		var buf bytes.Buffer
		if err := json.Indent(&buf, []byte(trimmed), "", "  "); err != nil {
			return "", err
		}
		return buf.String(), nil
	case TransformJSONMinify:
		trimmed := strings.TrimSpace(input)
		if !LooksLikeJSON(trimmed) {
			return "", fmt.Errorf("%w: not valid JSON", ErrInvalidTransformInput)
		}
		var buf bytes.Buffer
		if err := json.Compact(&buf, []byte(trimmed)); err != nil {
			return "", err
		}
		return buf.String(), nil
	case TransformStripANSI:
		return ansiEscapePattern.ReplaceAllString(input, ""), nil
	case TransformDedent:
		return dedentText(input), nil
	case TransformSingleLineJoin:
		return singleLineJoinText(input), nil
	case TransformMarkdownLink:
		return formatMarkdownLink(input)
	default:
		return "", fmt.Errorf("%w: unknown transform %q", ErrInvalidTransformInput, id)
	}
}

func stripTrackingURL(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	u, err := url.Parse(trimmed)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return "", fmt.Errorf("%w: not a valid URL", ErrInvalidTransformInput)
	}
	if u.RawQuery != "" {
		q := u.Query()
		for k := range q {
			if isTrackingQueryKey(k) {
				q.Del(k)
			}
		}
		u.RawQuery = q.Encode()
	}
	return u.String(), nil
}

func dedentText(input string) string {
	norm := strings.ReplaceAll(input, "\r\n", "\n")
	lines := strings.Split(norm, "\n")
	minIndent := -1
	for _, line := range lines {
		if strings.TrimSpace(line) == "" {
			continue
		}
		indent := 0
		for indent < len(line) && (line[indent] == ' ' || line[indent] == '\t') {
			indent++
		}
		if minIndent == -1 || indent < minIndent {
			minIndent = indent
		}
	}
	if minIndent <= 0 {
		return norm
	}
	for i, line := range lines {
		if strings.TrimSpace(line) == "" {
			lines[i] = ""
			continue
		}
		if len(line) >= minIndent {
			lines[i] = line[minIndent:]
		}
	}
	return strings.Join(lines, "\n")
}

func singleLineJoinText(input string) string {
	fields := strings.Fields(strings.ReplaceAll(input, "\r\n", "\n"))
	return strings.Join(fields, " ")
}

func formatMarkdownLink(input string) (string, error) {
	trimmed := strings.TrimSpace(input)
	if trimmed == "" {
		return "", fmt.Errorf("%w: empty input", ErrInvalidTransformInput)
	}
	lines := strings.Split(strings.ReplaceAll(trimmed, "\r\n", "\n"), "\n")
	if len(lines) == 1 {
		u, err := url.Parse(trimmed)
		if err != nil || u.Scheme == "" || u.Host == "" {
			return "", fmt.Errorf("%w: expected http/https URL", ErrInvalidTransformInput)
		}
		label := u.Host
		if path := strings.Trim(u.Path, "/"); path != "" {
			label = u.Host + "/" + path
		}
		return fmt.Sprintf("[%s](%s)", label, trimmed), nil
	}
	if len(lines) == 2 {
		title := strings.TrimSpace(lines[0])
		rawURL := strings.TrimSpace(lines[1])
		if u, err := url.Parse(rawURL); err == nil && u.Scheme != "" && u.Host != "" && title != "" {
			return fmt.Sprintf("[%s](%s)", title, rawURL), nil
		}
		if u, err := url.Parse(title); err == nil && u.Scheme != "" && u.Host != "" && rawURL != "" {
			return fmt.Sprintf("[%s](%s)", rawURL, title), nil
		}
	}
	return "", fmt.Errorf("%w: expected URL or title+URL", ErrInvalidTransformInput)
}
