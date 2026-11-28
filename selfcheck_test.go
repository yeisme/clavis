package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/yeisme/clavis/internal/storage"
	"github.com/yeisme/clavis/pkg/core/config"
	"github.com/yeisme/clavis/pkg/core/inputengine"
)

func TestRunReleaseDrillExercisesIsolatedReleasePaths(t *testing.T) {
	result, err := runReleaseDrill()
	if err != nil {
		t.Fatalf("runReleaseDrill: %v", err)
	}
	if result.configFiles == 0 {
		t.Fatal("isolated config initialization produced no files")
	}
	if result.schema != storage.AppSchemaVersion {
		t.Fatalf("isolated schema=%d, want %d", result.schema, storage.AppSchemaVersion)
	}
	if result.migration != storage.AppSchemaVersion {
		t.Fatalf("isolated migration steps=%d, want %d", result.migration, storage.AppSchemaVersion)
	}
	if !result.dictionaryOK {
		t.Fatal("isolated dictionary drill did not succeed")
	}
	if result.permissions == "" {
		t.Fatal("isolated permission diagnosis was empty")
	}
}

func TestRunSelfCheckRemainsReadOnlyWithMissingTMPDIR(t *testing.T) {
	fakeHome := t.TempDir()
	t.Setenv("HOME", fakeHome)
	t.Setenv("USERPROFILE", fakeHome)
	t.Setenv("CLAVIS_LOG_DIR", t.TempDir())
	t.Setenv("TMPDIR", filepath.Join(fakeHome, "missing-tmp"))

	var out bytes.Buffer
	if err := runSelfCheck(&out); err != nil {
		t.Fatalf("runSelfCheck: %v", err)
	}
	text := out.String()
	if !strings.Contains(text, "self-check ok") {
		t.Fatalf("self-check did not complete successfully:\n%s", text)
	}
	if strings.Contains(text, "release drill") {
		t.Fatalf("self-check ran the release drill:\n%s", text)
	}
	cfgDir := filepath.Join(fakeHome, ".config", "clavis")
	if _, err := os.Stat(cfgDir); !os.IsNotExist(err) {
		t.Fatalf("self-check release drill touched user config dir: %v", err)
	}
}

func TestRunSelfCheckReadOnlyOnMissingAndEmptyConfigDir(t *testing.T) {
	t.Run("missing config dir stays absent", func(t *testing.T) {
		fakeHome := t.TempDir()
		t.Setenv("HOME", fakeHome)
		t.Setenv("USERPROFILE", fakeHome)

		var out bytes.Buffer
		if err := runSelfCheck(&out); err != nil {
			t.Fatalf("runSelfCheck error: %v", err)
		}
		text := out.String()
		if !strings.Contains(text, "config: defaults") || !strings.Contains(text, "self-check ok") {
			t.Fatalf("unexpected self-check output:\n%s", text)
		}
		if !strings.Contains(text, "daemon runtime: status=") || !strings.Contains(text, "heal_cooldown=") {
			t.Fatalf("expected daemon runtime health line in self-check output:\n%s", text)
		}
		if !strings.Contains(text, "input method mode: inline-hook (second-IME") {
			t.Fatalf("expected second-IME inline-hook mode line in self-check output:\n%s", text)
		}
		if !strings.Contains(text, "logs dir:") {
			t.Fatalf("expected logs dir line in self-check output:\n%s", text)
		}
		if strings.Contains(text, "permissions: accessibility=") && !strings.Contains(text, "screen-recording=") {
			t.Fatalf("expected screen-recording status in permissions line:\n%s", text)
		}
		cfgDir := filepath.Join(fakeHome, ".config", "clavis")
		if _, err := os.Stat(cfgDir); !os.IsNotExist(err) {
			t.Fatalf("self-check must not create missing config dir %s, stat err=%v", cfgDir, err)
		}
	})

	t.Run("empty config dir stays empty", func(t *testing.T) {
		fakeHome := t.TempDir()
		t.Setenv("HOME", fakeHome)
		t.Setenv("USERPROFILE", fakeHome)

		cfgDir := filepath.Join(fakeHome, ".config", "clavis")
		if err := os.MkdirAll(cfgDir, 0o755); err != nil {
			t.Fatalf("MkdirAll: %v", err)
		}

		var out bytes.Buffer
		if err := runSelfCheck(&out); err != nil {
			t.Fatalf("runSelfCheck error: %v", err)
		}
		text := out.String()
		if !strings.Contains(text, "config: defaults") || !strings.Contains(text, "self-check ok") {
			t.Fatalf("unexpected self-check output:\n%s", text)
		}
		if !strings.Contains(text, "daemon runtime: status=") || !strings.Contains(text, "heal_cooldown=") {
			t.Fatalf("expected daemon runtime health line in self-check output:\n%s", text)
		}
		if !strings.Contains(text, "input method mode: inline-hook (second-IME") {
			t.Fatalf("expected second-IME inline-hook mode line in self-check output:\n%s", text)
		}
		if !strings.Contains(text, "logs dir:") {
			t.Fatalf("expected logs dir line in self-check output:\n%s", text)
		}
		if strings.Contains(text, "permissions: accessibility=") && !strings.Contains(text, "screen-recording=") {
			t.Fatalf("expected screen-recording status in permissions line:\n%s", text)
		}
		entries, err := os.ReadDir(cfgDir)
		if err != nil {
			t.Fatalf("ReadDir: %v", err)
		}
		if len(entries) != 0 {
			names := make([]string, len(entries))
			for i, e := range entries {
				names[i] = e.Name()
			}
			t.Fatalf("self-check must remain read-only on an empty config dir, created files: %v", names)
		}
	})

	t.Run("partial config dir is loaded read-only without creating missing files", func(t *testing.T) {
		fakeHome := t.TempDir()
		t.Setenv("HOME", fakeHome)
		t.Setenv("USERPROFILE", fakeHome)

		cfgDir := filepath.Join(fakeHome, ".config", "clavis")
		if err := os.MkdirAll(cfgDir, 0o755); err != nil {
			t.Fatalf("MkdirAll: %v", err)
		}
		mainCfg := config.DefaultMainConfig()
		mainCfg.InputEngine.Enabled = true
		mainCfg.InputEngine.Scheme = "xiaohe"
		if err := os.WriteFile(filepath.Join(cfgDir, string(config.FileMain)), []byte(mainCfg.Encode()), 0o644); err != nil {
			t.Fatalf("WriteFile config.toml: %v", err)
		}

		var out bytes.Buffer
		if err := runSelfCheck(&out); err != nil {
			t.Fatalf("runSelfCheck error: %v", err)
		}
		text := out.String()
		if !strings.Contains(text, "config: loaded") {
			t.Fatalf("expected loaded partial config, got:\n%s", text)
		}
		if !strings.Contains(text, `scheme="xiaohe"`) {
			t.Fatalf("expected xiaohe scheme in output, got:\n%s", text)
		}
		if !strings.Contains(text, `typing "nihc" -> `) || !strings.Contains(text, "你好") {
			t.Fatalf("expected xiaohe probe to produce 你好, got:\n%s", text)
		}
		entries, err := os.ReadDir(cfgDir)
		if err != nil {
			t.Fatalf("ReadDir: %v", err)
		}
		if len(entries) != 1 || entries[0].Name() != string(config.FileMain) {
			t.Fatalf("self-check must not create missing sibling files, entries=%v", entries)
		}
	})

	t.Run("reports recent crash log when present without writing config", func(t *testing.T) {
		fakeHome := t.TempDir()
		logDir := t.TempDir()
		t.Setenv("HOME", fakeHome)
		t.Setenv("USERPROFILE", fakeHome)
		t.Setenv("CLAVIS_LOG_DIR", logDir)
		crashFile := filepath.Join(logDir, "crash-latest.log")
		if err := os.WriteFile(crashFile, []byte("panic: sample crash\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		var out bytes.Buffer
		if err := runSelfCheck(&out); err != nil {
			t.Fatalf("runSelfCheck: %v", err)
		}
		if !strings.Contains(out.String(), "recent crash log: "+crashFile) {
			t.Fatalf("expected recent crash log in self-check output:\n%s", out.String())
		}
	})

	t.Run("reports env AI key source without ai-keys.toml and stays read-only", func(t *testing.T) {
		fakeHome := t.TempDir()
		t.Setenv("HOME", fakeHome)
		t.Setenv("USERPROFILE", fakeHome)
		t.Setenv("CLAVIS_LOG_DIR", t.TempDir())
		t.Setenv("DEEPSEEK_API_KEY", "sk-selfcheck-env-dummy-key")
		var out bytes.Buffer
		if err := runSelfCheck(&out); err != nil {
			t.Fatalf("runSelfCheck: %v", err)
		}
		if !strings.Contains(out.String(), "ai key source: env (DEEPSEEK_API_KEY)") {
			t.Fatalf("expected env AI key source in self-check output:\n%s", out.String())
		}
		cfgDir := filepath.Join(fakeHome, ".config", "clavis")
		if _, err := os.Stat(cfgDir); !os.IsNotExist(err) {
			t.Fatalf("self-check created config dir unexpectedly: err=%v", err)
		}
	})
}

func TestProbeInputEngineSupportsAllSchemes(t *testing.T) {
	dict, _ := inputengine.LoadUserDictionary()
	schemes := []struct {
		scheme  string
		wantSeq string
	}{
		{"", "nihao"},
		{"quanpin", "nihao"},
		{"xiaohe", "nihc"},
		{"ziranma", "nihc"},
		{"microsoft", "nihk"},
		{"sogou", "nihk"},
		{"pinyin_plus", "nihk"},
	}
	for _, tc := range schemes {
		t.Run("scheme_"+tc.scheme, func(t *testing.T) {
			ie := config.DefaultInputEngineConfig()
			ie.Scheme = tc.scheme
			var out bytes.Buffer
			probeInputEngine(&out, ie, dict)
			got := out.String()
			if !strings.Contains(got, `typing "`+tc.wantSeq+`" -> `) {
				t.Fatalf("probe output = %q, want sequence %q", got, tc.wantSeq)
			}
			if !strings.Contains(got, "你好") {
				t.Fatalf("scheme %q probe failed to produce 你好: %q", tc.scheme, got)
			}
		})
	}
}
