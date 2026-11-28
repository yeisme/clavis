package uiapp

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/yeisme/clavis/internal/diag"
	"github.com/yeisme/clavis/pkg/core/agentsession"
	"github.com/yeisme/clavis/pkg/core/clipboard"
	"github.com/yeisme/clavis/pkg/core/config"
)

// hermeticHome is the empty HOME every test in this package runs under.
var hermeticHome string

// productionHerdrExecutor is defaultHerdrExecutor as the app ships it, kept so a
// test can check TestMain's override has not leaked into production code.
var productionHerdrExecutor func() agentsession.CommandExecutor

// TestMain keeps the uiapp suite off the developer's machine state.
//
// A controller starts an Agent refresh as it is built. Left alone, that refresh
// reads the user's real Codex, Claude and DSH sessions from $HOME and runs the
// real `herdr` CLI against the live daemon. Tests then raced it: a wedged
// herdr, a large ~/.claude/projects or a busy Codex database made "startup
// agent refresh settle" time out under -race, and what the Agent tab showed
// depended on whichever sessions the machine happened to have. So the whole
// package runs against an empty HOME and never reaches the real herdr: not
// through a controller's default executor, nor through the package's focuser.
// A test that needs either builds its own: a fake agentsession.CommandExecutor,
// t.Setenv("HOME", dir), or setAgentFocuserForTest.
func TestMain(m *testing.M) {
	os.Exit(runHermetic(m))
}

func runHermetic(m *testing.M) int {
	clearHermeticEnvironment()
	home, err := os.MkdirTemp("", "clavis-uiapp-home-")
	if err != nil {
		fmt.Fprintln(os.Stderr, "uiapp tests: cannot create a hermetic HOME:", err)
		return 1
	}
	defer os.RemoveAll(home)
	hermeticHome = home
	if err := os.Setenv(homeEnvVar(), home); err != nil {
		fmt.Fprintf(os.Stderr, "uiapp tests: cannot set %s: %v\n", homeEnvVar(), err)
		return 1
	}
	dataDir := diag.DefaultDataDir()
	rel, relErr := filepath.Rel(home, dataDir)
	if relErr != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		fmt.Fprintln(os.Stderr, "uiapp tests: DefaultDataDir escaped the hermetic HOME")
		return 1
	}
	productionHerdrExecutor = defaultHerdrExecutor
	defaultHerdrExecutor = func() agentsession.CommandExecutor { return disabledHerdrExecutor{} }
	agentFocuserMu.Lock()
	agentFocuser = agentsession.NewHerdrFocuserWithExecutor(disabledHerdrExecutor{})
	agentFocuserMu.Unlock()
	return m.Run()
}

func clearHermeticEnvironment() {
	for _, entry := range os.Environ() {
		key, _, ok := strings.Cut(entry, "=")
		if !ok {
			continue
		}
		if key == "CLAVIS_DATA_DIR" || key == "CLAVIS_LOG_DIR" || strings.HasPrefix(key, "XDG_") || strings.Contains(key, "API_KEY") || strings.Contains(key, "APIKEY") {
			_ = os.Unsetenv(key)
		}
	}
}

// homeEnvVar is the variable os.UserHomeDir reads on this platform.
func homeEnvVar() string {
	switch runtime.GOOS {
	case "windows":
		return "USERPROFILE"
	case "plan9":
		return "home"
	}
	return "HOME"
}

// TestHarnessIsHermetic pins what TestMain promises, so a test binary that
// loses it fails here by name instead of flaking in whichever test happens to
// read the machine's sessions or talk to its herdr daemon.
func TestHarnessIsHermetic(t *testing.T) {
	home, err := os.UserHomeDir()
	if err != nil || home != hermeticHome || hermeticHome == "" {
		t.Fatalf("HOME = %q (err %v), want the hermetic %q", home, err, hermeticHome)
	}

	// A controller built with no executor must get the disabled one. Checked by
	// type, not by asking it to find herdr: on a machine without herdr the real
	// executor would also say "not found".
	cfgStore := config.NewConfigStore(t.TempDir())
	if _, err := cfgStore.LoadOrInitialize(); err != nil {
		t.Fatalf("LoadOrInitialize: %v", err)
	}
	ctrl := NewAppController(Options{
		ConfigStore:     cfgStore,
		ClipboardStore:  clipboard.NewMemoryStore(clipboard.NewPrivacyFilter()),
		ClipboardWriter: func(string) {},
	})
	t.Cleanup(ctrl.Close)
	waitAgentRefreshSettled(t, ctrl)
	if _, ok := ctrl.currentHerdrExecutor().(disabledHerdrExecutor); !ok {
		t.Errorf("a controller built without an executor got %T, want the disabled one", ctrl.currentHerdrExecutor())
	}
	if _, ok := (&AppController{}).currentHerdrExecutor().(disabledHerdrExecutor); !ok {
		t.Errorf("a bare controller falls back to %T, want the disabled one", (&AppController{}).currentHerdrExecutor())
	}

	// And the override must not have reached the shipped default.
	if got, want := reflect.TypeOf(productionHerdrExecutor()), reflect.TypeOf(agentsession.NewCommandExecutor()); got != want {
		t.Errorf("production default executor is %v, want the real one (%v)", got, want)
	}

	// The package-level focuser must not shell out to the real herdr either.
	agentFocuserMu.RLock()
	focuser := agentFocuser
	agentFocuserMu.RUnlock()
	if ok, _ := focuser.Available(context.Background()); ok {
		t.Error("the package focuser finds a herdr to focus; tests must never reach the real CLI")
	}
}

// agentSettleTimeout bounds how long a test waits for an Agent refresh to
// settle. It is a hang detector, not a performance assertion: the wait ends the
// moment the refresh publishes, and each provider has its own deadline, so a
// healthy refresh takes well under a second. A short fixed bound only turns a
// loaded -race run into a flaky failure.
const agentSettleTimeout = 45 * time.Second

// waitAgentRefreshSettled blocks until the Agent refresh NewAppController
// started has returned: result published and the tail work after it (QuickJump
// sync, repaint) done. Waiting for the published result alone is not enough:
// the tail reads controller fields that a test may assign right after
// construction, so it could race those writes.
//
// Only newTestController and newInteractionFixture call it for you. A test that
// builds a controller with NewAppController directly and then assigns exported
// fields (FileSearcher, ClipboardWriter, OnRepaint…) or seeds Agent state must
// call it first.
func waitAgentRefreshSettled(t *testing.T, ctrl *AppController) {
	t.Helper()
	if ctrl.agentStartupDone == nil { // not built by NewAppController: no refresh was started
		return
	}
	select {
	case <-ctrl.agentStartupDone:
	case <-time.After(agentSettleTimeout):
		res := ctrl.agentRecordedOperationResult()
		t.Fatalf("startup agent refresh did not return within %s: refreshing=%v state=%q message=%q",
			agentSettleTimeout, ctrl.agentRefreshing(), res.State, res.Message)
	}
}
