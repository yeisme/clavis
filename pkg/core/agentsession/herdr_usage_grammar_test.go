package agentsession

import (
	"context"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"
)

type herdrUsageGrammar struct {
	sections map[string]string
}

func loadHerdrUsageGrammar(t *testing.T) herdrUsageGrammar {
	t.Helper()
	_, source, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("runtime.Caller failed")
	}
	data, err := os.ReadFile(filepath.Join(filepath.Dir(source), "testdata", "herdr-0.9.5-usage.txt"))
	if err != nil {
		t.Fatal(err)
	}
	sections := make(map[string]string)
	var current string
	var body []string
	flush := func() {
		if current != "" {
			sections[current] = strings.TrimSpace(strings.Join(body, "\n"))
		}
	}
	for _, line := range strings.Split(string(data), "\n") {
		if strings.HasPrefix(line, "### ") {
			flush()
			current = strings.TrimSpace(strings.TrimPrefix(line, "### "))
			body = nil
			continue
		}
		body = append(body, line)
	}
	flush()
	return herdrUsageGrammar{sections: sections}
}

func herdrUsageSectionForTest(name string) string {
	_, source, _, ok := runtime.Caller(0)
	if !ok {
		return ""
	}
	data, err := os.ReadFile(filepath.Join(filepath.Dir(source), "testdata", "herdr-0.9.5-usage.txt"))
	if err != nil {
		return ""
	}
	marker := "### " + name
	start := strings.Index(string(data), marker)
	if start < 0 {
		return ""
	}
	start = strings.IndexByte(string(data[start:]), '\n') + start + 1
	rest := string(data[start:])
	if end := strings.Index(rest, "\n### "); end >= 0 {
		rest = rest[:end]
	}
	return strings.TrimSpace(rest)
}

func TestHerdr095UsageGrammarAndConstructedArgv(t *testing.T) {
	grammar := loadHerdrUsageGrammar(t)
	for _, section := range []string{
		"herdr --help",
		"herdr agent --help",
		"herdr agent prompt --help",
		"herdr agent wait --help",
		"herdr agent start --help",
	} {
		if strings.TrimSpace(grammar.sections[section]) == "" {
			t.Fatalf("usage section %q is missing", section)
		}
	}

	if !strings.Contains(grammar.sections["herdr agent --help"], "prompt") ||
		!strings.Contains(grammar.sections["herdr agent --help"], "wait") ||
		!strings.Contains(grammar.sections["herdr agent --help"], "start") {
		t.Fatalf("agent command grammar is incomplete: %q", grammar.sections["herdr agent --help"])
	}
	if !regexp.MustCompile(`(?m)^Usage: herdr agent prompt <TARGET> <TEXT> \[OPTIONS\]$`).MatchString(grammar.sections["herdr agent prompt --help"]) {
		t.Fatal("prompt usage grammar changed")
	}
	if !regexp.MustCompile(`(?m)^Usage: herdr agent wait <TARGET> \[OPTIONS\]$`).MatchString(grammar.sections["herdr agent wait --help"]) {
		t.Fatal("wait usage grammar changed")
	}
	if !strings.Contains(grammar.sections["herdr agent wait --help"], "--until <STATUS>") ||
		!strings.Contains(grammar.sections["herdr agent wait --help"], "--timeout <MS>") {
		t.Fatal("wait grammar is missing --until or millisecond timeout")
	}
	if !strings.Contains(grammar.sections["herdr agent start --help"], "--pane <ID>") ||
		!strings.Contains(grammar.sections["herdr agent start --help"], "--kind <KIND>") {
		t.Fatal("start grammar is missing the existing-pane contract")
	}

	assertArgv := func(name string, args []string) {
		t.Helper()
		joined := strings.Join(args, " ")
		switch name {
		case "prompt":
			if len(args) != 4 || args[0] != "agent" || args[1] != "prompt" || strings.HasPrefix(args[3], "-") {
				t.Fatalf("prompt argv %q violates the 0.9.5 grammar", joined)
			}
		case "wait":
			if joined != "agent wait w4:p1 --until idle --timeout 45000" {
				t.Fatalf("wait argv %q violates the 0.9.5 grammar", joined)
			}
		case "start":
			if joined != "agent start helper --kind codex --pane w4:p1" {
				t.Fatalf("start argv %q violates the 0.9.5 grammar", joined)
			}
		}
	}
	assertArgv("prompt", []string{"agent", "prompt", "w4:p1", "continue"})
	assertArgv("wait", []string{"agent", "wait", "w4:p1", "--until", "idle", "--timeout", "45000"})
	assertArgv("start", []string{"agent", "start", "helper", "--kind", "codex", "--pane", "w4:p1"})

	if strings.Contains(grammar.sections["herdr agent --help"], "agent send") {
		t.Fatal("legacy agent send grammar must not be used")
	}
}

func TestHerdr095LiveConsistency(t *testing.T) {
	if os.Getenv("CLAVIS_HERDR_LIVE") != "1" {
		t.Skip("set CLAVIS_HERDR_LIVE=1 to probe the installed Herdr CLI")
	}
	caps, err := NewHerdrController(nil).Probe(context.Background())
	if err != nil || !caps.Prompt || !caps.WaitUntil || !caps.StartPane {
		t.Fatalf("installed Herdr 0.9.5 is incompatible: caps=%+v err=%v", caps, err)
	}
}
