//go:build darwin

package capture

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"syscall"
	"testing"
)

type fakeProcHandle struct {
	signals []os.Signal
	done    chan error
}

func (p *fakeProcHandle) PID() int { return 4242 }
func (p *fakeProcHandle) Signal(sig os.Signal) error {
	p.signals = append(p.signals, sig)
	select {
	case p.done <- nil:
	default:
	}
	return nil
}
func (p *fakeProcHandle) Wait() error { return <-p.done }

type fakeProcStarter struct {
	startedArgs []string
	proc        *fakeProcHandle
}

func (s *fakeProcStarter) LookPath(string) (string, error) { return "/usr/sbin/screencapture", nil }
func (s *fakeProcStarter) Start(_ string, args ...string) (ProcessHandle, error) {
	s.startedArgs = append([]string(nil), args...)
	outPath := args[len(args)-1]
	_ = os.WriteFile(outPath, []byte("fake-mov-data"), 0o644)
	return s.proc, nil
}

func TestDarwinRecorderUsesSIGINTSafeStop(t *testing.T) {
	outPath := filepath.Join(t.TempDir(), "test.mov")
	proc := &fakeProcHandle{done: make(chan error, 1)}
	starter := &fakeProcStarter{proc: proc}
	rec := NewRecorderWithStarter(starter)

	sess, err := rec.Start(context.Background(), RecordOptions{
		Mode:         RecordModeArea,
		OutputPath:   outPath,
		IncludeAudio: true,
		ShowClicks:   true,
	})
	if err != nil {
		t.Fatalf("Start failed: %v", err)
	}
	if sess.OutputPath != outPath || !rec.Status().Recording {
		t.Fatalf("unexpected status/session: %+v %+v", sess, rec.Status())
	}
	if !slices.Contains(starter.startedArgs, "-v") || !slices.Contains(starter.startedArgs, "-g") || !slices.Contains(starter.startedArgs, "-k") {
		t.Fatalf("missing screencapture recording flags: %v", starter.startedArgs)
	}

	res, err := rec.Stop(context.Background())
	if err != nil {
		t.Fatalf("Stop failed: %v", err)
	}
	if len(proc.signals) == 0 || proc.signals[0] != syscall.SIGINT {
		t.Fatalf("expected SIGINT graceful stop, got %v", proc.signals)
	}
	if res.SizeBytes == 0 || res.Cancelled || rec.Status().Recording {
		t.Fatalf("unexpected Stop result: %+v status=%+v", res, rec.Status())
	}
}
