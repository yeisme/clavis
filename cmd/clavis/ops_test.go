package main

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/yeisme/clavis/internal/capture"
	"github.com/yeisme/clavis/internal/diag"
	"github.com/yeisme/clavis/internal/secrets"
	"github.com/yeisme/clavis/internal/storage"
	"github.com/yeisme/clavis/internal/telemetry"
	"github.com/yeisme/clavis/pkg/core/clipboard"
	"github.com/yeisme/clavis/pkg/core/config"
)

func TestCLIDoctorDiagBackupRestoreAndUninstall(t *testing.T) {
	base := t.TempDir()
	cfgDir := filepath.Join(base, "missing-cfg")
	dataDir := filepath.Join(base, "missing-data")
	logDir := filepath.Join(base, "logs")
	t.Setenv(diag.EnvLogDir, logDir)
	t.Setenv(diag.EnvDataDir, dataDir)

	// 1. doctor --json stays strictly read-only on missing configDir/dataDir.
	var out, errBuf bytes.Buffer
	if err := Run([]string{"doctor", "--config-dir", cfgDir, "--data-dir", dataDir, "--json"}, &out, &errBuf); err != nil {
		t.Fatalf("doctor --json failed: %v stderr=%s", err, errBuf.String())
	}
	var report diag.DoctorReport
	if err := json.Unmarshal(out.Bytes(), &report); err != nil {
		t.Fatalf("unmarshal doctor report: %v\n%s", err, out.String())
	}
	if _, statErr := os.Stat(cfgDir); !os.IsNotExist(statErr) {
		t.Fatal("doctor created missing config dir")
	}

	// 2. Seed config + secret and run diag export -o <zip>.
	store := config.NewConfigStore(cfgDir)
	if _, err := store.LoadOrInitialize(); err != nil {
		t.Fatal(err)
	}
	apiSecret := "sk-cli-diag-secret-998877"
	if err := secrets.NewFileStore(secrets.DefaultKeysPath(cfgDir)).SaveKey(store.Current().Main.AI.ActiveProfile().KeychainAccount, apiSecret); err != nil {
		t.Fatal(err)
	}
	zipPath := filepath.Join(base, "diag.zip")
	out.Reset()
	if err := Run([]string{"diag", "export", "-o", zipPath, "--config-dir", cfgDir, "--data-dir", dataDir, "--json"}, &out, &errBuf); err != nil {
		t.Fatalf("diag export failed: %v", err)
	}
	zr, err := zip.OpenReader(zipPath)
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range zr.File {
		rc, openErr := f.Open()
		if openErr != nil {
			t.Fatal(openErr)
		}
		raw, _ := io.ReadAll(rc)
		_ = rc.Close()
		if strings.Contains(string(raw), apiSecret) {
			_ = zr.Close()
			t.Fatalf("diag zip leaked api secret in %s", f.Name)
		}
	}
	_ = zr.Close()

	// 3. backup & restore fail-closed on tamper & clean restore.
	backupDir := filepath.Join(base, "backup")
	out.Reset()
	if err := Run([]string{"backup", "--out", backupDir, "--config-dir", cfgDir, "--data-dir", dataDir, "--json"}, &out, &errBuf); err != nil {
		t.Fatalf("backup failed: %v", err)
	}
	dstCfg := filepath.Join(base, "dst-cfg")
	dstData := filepath.Join(base, "dst-data")
	mainTOML := filepath.Join(backupDir, "config", "config.toml")
	origTOML, err := os.ReadFile(mainTOML)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(mainTOML, append(append([]byte(nil), origTOML...), []byte("\n# tampered\n")...), 0o600); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	if err := Run([]string{"restore", "--from", backupDir, "--config-dir", dstCfg, "--data-dir", dstData}, &out, &errBuf); err == nil {
		t.Fatal("restore accepted tampered config.toml")
	}
	if err := os.WriteFile(mainTOML, origTOML, 0o600); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	if err := Run([]string{"restore", "--from", backupDir, "--config-dir", dstCfg, "--data-dir", dstData, "--json"}, &out, &errBuf); err != nil {
		t.Fatalf("restore failed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dstCfg, "config.toml")); err != nil {
		t.Fatalf("restored config.toml missing: %v", err)
	}

	// 4. uninstall --dry-run preserves dstCfg.
	prevLA := uninstallLaunchAgentFn
	uninstallLaunchAgentFn = func() error { return nil }
	t.Cleanup(func() { uninstallLaunchAgentFn = prevLA })
	out.Reset()
	if err := Run([]string{"uninstall", "--purge-data", "--dry-run", "--config-dir", dstCfg, "--data-dir", dstData, "--json"}, &out, &errBuf); err != nil {
		t.Fatalf("uninstall --dry-run failed: %v", err)
	}
	if _, err := os.Stat(dstCfg); err != nil {
		t.Fatalf("uninstall --dry-run removed config dir: %v", err)
	}

	// 5. diag profile --no-cpu writes private 0600 pprof files.
	profileDir := filepath.Join(base, "profiles")
	out.Reset()
	if err := Run([]string{"diag", "profile", "--out", profileDir, "--no-cpu", "--json"}, &out, &errBuf); err != nil {
		t.Fatalf("diag profile failed: %v stderr=%s", err, errBuf.String())
	}
	var profRes diag.ProfileResult
	if err := json.Unmarshal(out.Bytes(), &profRes); err != nil {
		t.Fatalf("unmarshal profile result: %v\n%s", err, out.String())
	}
	if len(profRes.Files) != 3 {
		t.Fatalf("expected 3 default pprof files, got %d: %+v", len(profRes.Files), profRes.Files)
	}
	for _, pf := range profRes.Files {
		fi, err := os.Stat(pf.Path)
		if err != nil || fi.Size() <= 0 {
			t.Fatalf("profile file %s invalid: err=%v fi=%v", pf.Path, err, fi)
		}
		if runtime.GOOS != "windows" && fi.Mode().Perm() != 0o600 {
			t.Fatalf("profile file %s perm = %o, want 600", pf.Path, fi.Mode().Perm())
		}
	}
}

func TestCLIDBCommands(t *testing.T) {
	base := t.TempDir()
	dataDir := filepath.Join(base, "data")
	mediaDir := filepath.Join(dataDir, "clipboard-media")
	dbPath := filepath.Join(dataDir, "clipboard.db")

	// Missing DB returns exitCodeNotReady cleanly.
	var out, errBuf bytes.Buffer
	err := Run([]string{"db", "stats", "--data-dir", dataDir}, &out, &errBuf)
	if ExitCode(err) != exitCodeNotReady {
		t.Fatalf("missing db exit code = %d, want %d (err=%v)", ExitCode(err), exitCodeNotReady, err)
	}

	store, err := storage.NewSQLiteClipboardStoreWithOptions(context.Background(), dbPath, clipboard.NewPrivacyFilter(), storage.SQLiteClipboardStoreOptions{MediaDir: mediaDir})
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}

	// Create an orphan content-addressed SHA256 file so compact GC cleans it.
	if err := os.MkdirAll(mediaDir, 0o700); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256([]byte("orphan-blob"))
	orphanPath := filepath.Join(mediaDir, hex.EncodeToString(sum[:])+".png")
	if err := os.WriteFile(orphanPath, []byte("orphan"), 0o600); err != nil {
		t.Fatal(err)
	}

	out.Reset()
	if err := Run([]string{"db", "stats", "--data-dir", dataDir, "--json"}, &out, &errBuf); err != nil {
		t.Fatalf("db stats --json failed: %v", err)
	}
	var st storage.DBStatsSnapshot
	if err := json.Unmarshal(out.Bytes(), &st); err != nil {
		t.Fatalf("unmarshal db stats: %v\n%s", err, out.String())
	}
	if st.SchemaVersion != storage.AppSchemaVersion {
		t.Fatalf("SchemaVersion = %d, want %d", st.SchemaVersion, storage.AppSchemaVersion)
	}

	out.Reset()
	if err := Run([]string{"db", "check", "--data-dir", dataDir, "--json"}, &out, &errBuf); err != nil {
		t.Fatalf("db check --json failed: %v", err)
	}
	var chk dbCheckResult
	if err := json.Unmarshal(out.Bytes(), &chk); err != nil || !chk.OK {
		t.Fatalf("expected db check OK, got %+v err=%v", chk, err)
	}

	out.Reset()
	if err := Run([]string{"db", "compact", "--vacuum", "--grace=0s", "--data-dir", dataDir, "--json"}, &out, &errBuf); err != nil {
		t.Fatalf("db compact failed: %v", err)
	}
	var cmp dbCompactResult
	if err := json.Unmarshal(out.Bytes(), &cmp); err != nil {
		t.Fatalf("unmarshal db compact: %v", err)
	}
	if !cmp.Optimized || !cmp.Vacuumed || cmp.OrphanGC.RemovedFiles != 1 {
		t.Fatalf("unexpected db compact result: %+v", cmp)
	}
	if _, statErr := os.Stat(orphanPath); !os.IsNotExist(statErr) {
		t.Fatalf("expected orphan file %s to be deleted", orphanPath)
	}

	// Corrupt DB must trigger exitCodeProtocol on db check.
	corruptDir := filepath.Join(base, "corrupt-data")
	if err := os.MkdirAll(corruptDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(corruptDir, "clipboard.db"), []byte("not-a-sqlite-database"), 0o600); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	chkErr := Run([]string{"db", "check", "--data-dir", corruptDir, "--json"}, &out, &errBuf)
	if chkErr == nil || ExitCode(chkErr) != exitCodeProtocol {
		t.Fatalf("expected corrupt db check exitCodeProtocol (%d), got %v (%d)", exitCodeProtocol, chkErr, ExitCode(chkErr))
	}
}

func TestCLITopCommand(t *testing.T) {
	base := t.TempDir()
	dataDir := filepath.Join(base, "data")
	store, err := storage.NewSQLiteClipboardStoreWithOptions(context.Background(), filepath.Join(dataDir, "clipboard.db"), clipboard.NewPrivacyFilter(), storage.SQLiteClipboardStoreOptions{})
	if err != nil {
		t.Fatal(err)
	}
	_ = store.Close()

	var out, errBuf bytes.Buffer
	if err := Run([]string{"top", "--data-dir", dataDir, "--json"}, &out, &errBuf); err != nil {
		t.Fatalf("top --json failed: %v", err)
	}
	var snap telemetry.TelemetrySnapshot
	if err := json.Unmarshal(out.Bytes(), &snap); err != nil {
		t.Fatalf("unmarshal top snapshot: %v\n%s", err, out.String())
	}
	if snap.DB == nil || snap.DB.SchemaVersion != storage.AppSchemaVersion {
		t.Fatalf("expected DB summary with schema v%d, got %+v", storage.AppSchemaVersion, snap.DB)
	}

	// Bounded --watch emits multiple JSON snapshots and exits cleanly.
	out.Reset()
	if err := Run([]string{"top", "--data-dir", dataDir, "--watch=90ms", "--interval=30ms", "--json"}, &out, &errBuf); err != nil {
		t.Fatalf("top --watch failed: %v", err)
	}
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) < 2 {
		t.Fatalf("expected >= 2 top samples under --watch, got %d (%q)", len(lines), out.String())
	}
}

type stubCLIRecorder struct {
	outPath string
}

func (r *stubCLIRecorder) Start(_ context.Context, opts capture.RecordOptions) (*capture.RecordingSession, error) {
	p := opts.OutputPath
	if p == "" {
		p = r.outPath
	}
	if err := os.WriteFile(p, []byte("fake-mov-data"), 0o600); err != nil {
		return nil, err
	}
	r.outPath = p
	return &capture.RecordingSession{
		ID:         "rec-stub",
		Mode:       opts.Mode,
		OutputPath: p,
		StartedAt:  time.Now().UTC(),
	}, nil
}

func (r *stubCLIRecorder) Stop(context.Context) (capture.RecordResult, error) {
	fi, _ := os.Stat(r.outPath)
	var sz int64
	if fi != nil {
		sz = fi.Size()
	}
	return capture.RecordResult{Path: r.outPath, DurationMs: 25, SizeBytes: sz}, nil
}

func (r *stubCLIRecorder) Status() capture.RecorderStatus { return capture.RecorderStatus{} }

func TestCLIRecordCommand(t *testing.T) {
	base := t.TempDir()
	prevRec := newRecorderFn
	prevMP4 := transcodeMP4Fn
	prevGIF := transcodeGIFFn
	t.Cleanup(func() {
		newRecorderFn = prevRec
		transcodeMP4Fn = prevMP4
		transcodeGIFFn = prevGIF
	})

	newRecorderFn = func() capture.Recorder {
		return &stubCLIRecorder{outPath: filepath.Join(base, "default.mov")}
	}
	transcodeMP4Fn = func(_ context.Context, _ capture.CommandRunner, _, outPath string, _ capture.TranscodeMP4Options) error {
		return os.WriteFile(outPath, []byte("mp4-bytes"), 0o600)
	}
	transcodeGIFFn = func(_ context.Context, _ capture.CommandRunner, _, _ string, _ capture.TranscodeGIFOptions) error {
		return errors.New("ffmpeg not installed")
	}

	// 1. MP4 transcode path.
	var out, errBuf bytes.Buffer
	targetMP4 := filepath.Join(base, "demo.mp4")
	if err := Run([]string{"record", "--mode=area", "--duration=10ms", "--format=mp4", "--out", targetMP4, "--json"}, &out, &errBuf); err != nil {
		t.Fatalf("record mp4 failed: %v", err)
	}
	var res recordCLIOutput
	if err := json.Unmarshal(out.Bytes(), &res); err != nil {
		t.Fatalf("unmarshal record output: %v\n%s", err, out.String())
	}
	if res.Format != "mp4" || res.Path != targetMP4 || res.Warning != "" {
		t.Fatalf("unexpected mp4 record result: %+v", res)
	}

	// 2. GIF failure falls back gracefully to raw .mov without erroring.
	out.Reset()
	targetGIF := filepath.Join(base, "demo.gif")
	if err := Run([]string{"record", "--mode=full", "--duration=10ms", "--format=gif", "--out", targetGIF, "--json"}, &out, &errBuf); err != nil {
		t.Fatalf("record gif fallback failed: %v", err)
	}
	res = recordCLIOutput{}
	if err := json.Unmarshal(out.Bytes(), &res); err != nil {
		t.Fatal(err)
	}
	if res.Format != "mov" || !strings.HasSuffix(res.Path, ".mov") || res.Warning == "" {
		t.Fatalf("expected graceful .mov fallback with warning, got %+v", res)
	}

	// 3. Invalid mode returns usage exit code.
	if err := Run([]string{"record", "--mode=invalid"}, &out, &errBuf); ExitCode(err) != exitCodeUsage {
		t.Fatalf("expected usage error for invalid mode, got %v", err)
	}
}
