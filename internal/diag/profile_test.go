package diag

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"
)

func TestExportProfilesPermissionsAndKinds(t *testing.T) {
	outDir := filepath.Join(t.TempDir(), "profiles")
	res, err := ExportProfiles(context.Background(), ProfileOptions{
		OutDir: outDir,
	})
	if err != nil {
		t.Fatalf("ExportProfiles defaults failed: %v", err)
	}
	if len(res.Files) != 3 {
		t.Fatalf("expected 3 default profile files (heap, allocs, goroutine), got %d: %+v", len(res.Files), res.Files)
	}
	if runtime.GOOS != "windows" {
		dirInfo, err := os.Stat(outDir)
		if err != nil {
			t.Fatal(err)
		}
		if dirInfo.Mode().Perm() != 0o700 {
			t.Fatalf("dir perm = %o, want 700", dirInfo.Mode().Perm())
		}
	}
	for _, pf := range res.Files {
		fi, err := os.Stat(pf.Path)
		if err != nil {
			t.Fatalf("stat %s: %v", pf.Path, err)
		}
		if pf.SizeBytes <= 0 || fi.Size() <= 0 {
			t.Fatalf("profile %s empty: %+v", pf.Kind, pf)
		}
		if runtime.GOOS != "windows" && fi.Mode().Perm() != 0o600 {
			t.Fatalf("profile %s perm = %o, want 600", pf.Kind, fi.Mode().Perm())
		}
	}
}

func TestExportProfilesCPUAndCancelCleanup(t *testing.T) {
	outDir := filepath.Join(t.TempDir(), "cpu-profiles")
	res, err := ExportProfiles(context.Background(), ProfileOptions{
		OutDir:      outDir,
		CPUDuration: 60 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("ExportProfiles CPU failed: %v", err)
	}
	if len(res.Files) != 1 || res.Files[0].Kind != "cpu" || res.Files[0].SizeBytes <= 0 {
		t.Fatalf("unexpected CPU result: %+v", res)
	}

	cancelDir := filepath.Join(t.TempDir(), "cancel-profiles")
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		time.Sleep(20 * time.Millisecond)
		cancel()
	}()
	_, err = ExportProfiles(ctx, ProfileOptions{
		OutDir:      cancelDir,
		CPUDuration: 2 * time.Second,
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled, got %v", err)
	}
	entries, err := os.ReadDir(cancelDir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("expected no leftover tmp files on cancel, found %d", len(entries))
	}
}
