package diag

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"runtime/pprof"
	"strings"
	"time"
)

const (
	defaultProfileCPUDuration = 0
	maxProfileCPUDuration     = 60 * time.Second
)

// ProfileOptions controls on-demand secret-free local pprof bundle capture.
// Zero network listeners are ever opened.
type ProfileOptions struct {
	OutDir           string
	CPUDuration      time.Duration
	IncludeHeap      bool
	IncludeAllocs    bool
	IncludeGoroutine bool
	IncludeBlock     bool
	IncludeMutex     bool
}

// ProfileFile describes one captured .pprof artifact.
type ProfileFile struct {
	Kind      string `json:"kind"`
	Path      string `json:"path"`
	SizeBytes int64  `json:"sizeBytes"`
}

// ProfileResult summarizes the files created by ExportProfiles.
type ProfileResult struct {
	Dir        string        `json:"dir"`
	CapturedAt string        `json:"capturedAt"`
	DurationMs int64         `json:"durationMs"`
	Files      []ProfileFile `json:"files"`
}

// ExportProfiles writes requested Go runtime profiles directly to 0o600 files
// inside opts.OutDir (default <LogDir>/profiles).
func ExportProfiles(ctx context.Context, opts ProfileOptions) (ProfileResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return ProfileResult{}, err
	}
	if opts.CPUDuration < 0 || opts.CPUDuration > maxProfileCPUDuration {
		return ProfileResult{}, fmt.Errorf("diag profile: invalid cpu duration %s (must be 0..%s)", opts.CPUDuration, maxProfileCPUDuration)
	}
	if !opts.IncludeHeap && !opts.IncludeAllocs && !opts.IncludeGoroutine && !opts.IncludeBlock && !opts.IncludeMutex && opts.CPUDuration == 0 {
		opts.IncludeHeap = true
		opts.IncludeAllocs = true
		opts.IncludeGoroutine = true
	}

	outDir := strings.TrimSpace(opts.OutDir)
	if outDir == "" {
		outDir = filepath.Join(DefaultLogDir(), "profiles")
	}
	if err := os.MkdirAll(outDir, 0o700); err != nil {
		return ProfileResult{}, fmt.Errorf("create profile dir: %w", err)
	}
	if runtime.GOOS != "windows" {
		_ = os.Chmod(outDir, 0o700)
	}

	start := time.Now().UTC()
	stamp := start.Format("20060102-150405")
	res := ProfileResult{
		Dir:        outDir,
		CapturedAt: start.Format(time.RFC3339),
	}

	if opts.CPUDuration > defaultProfileCPUDuration {
		pf, err := captureCPUProfile(ctx, outDir, stamp, opts.CPUDuration)
		if err != nil {
			return ProfileResult{}, err
		}
		res.Files = append(res.Files, pf)
	}

	named := []struct {
		enabled bool
		kind    string
		pprofID string
	}{
		{opts.IncludeHeap, "heap", "heap"},
		{opts.IncludeAllocs, "allocs", "allocs"},
		{opts.IncludeGoroutine, "goroutine", "goroutine"},
		{opts.IncludeBlock, "block", "block"},
		{opts.IncludeMutex, "mutex", "mutex"},
	}
	for _, spec := range named {
		if !spec.enabled {
			continue
		}
		if err := ctx.Err(); err != nil {
			return ProfileResult{}, err
		}
		pf, err := captureLookupProfile(outDir, stamp, spec.kind, spec.pprofID)
		if err != nil {
			return ProfileResult{}, err
		}
		res.Files = append(res.Files, pf)
	}

	res.DurationMs = time.Since(start).Milliseconds()
	return res, nil
}

func captureCPUProfile(ctx context.Context, outDir, stamp string, dur time.Duration) (ProfileFile, error) {
	finalPath := filepath.Join(outDir, fmt.Sprintf("cpu-%s.pprof", stamp))
	tmpPath := finalPath + ".tmp"
	f, err := openPrivateTempFile(tmpPath)
	if err != nil {
		return ProfileFile{}, err
	}
	cleanupTmp := func() {
		_ = f.Close()
		_ = os.Remove(tmpPath)
	}
	if err := pprof.StartCPUProfile(f); err != nil {
		cleanupTmp()
		return ProfileFile{}, fmt.Errorf("start cpu profile: %w", err)
	}

	timer := time.NewTimer(dur)
	select {
	case <-timer.C:
		pprof.StopCPUProfile()
	case <-ctx.Done():
		timer.Stop()
		pprof.StopCPUProfile()
		cleanupTmp()
		return ProfileFile{}, ctx.Err()
	}

	return finalizePrivateProfileFile(f, tmpPath, finalPath, "cpu")
}

func captureLookupProfile(outDir, stamp, kind, pprofID string) (ProfileFile, error) {
	prof := pprof.Lookup(pprofID)
	if prof == nil {
		return ProfileFile{}, fmt.Errorf("diag profile: unknown pprof profile %q", pprofID)
	}
	finalPath := filepath.Join(outDir, fmt.Sprintf("%s-%s.pprof", kind, stamp))
	tmpPath := finalPath + ".tmp"
	f, err := openPrivateTempFile(tmpPath)
	if err != nil {
		return ProfileFile{}, err
	}
	if err := prof.WriteTo(f, 0); err != nil {
		_ = f.Close()
		_ = os.Remove(tmpPath)
		return ProfileFile{}, fmt.Errorf("write %s profile: %w", kind, err)
	}
	return finalizePrivateProfileFile(f, tmpPath, finalPath, kind)
}

func openPrivateTempFile(tmpPath string) (*os.File, error) {
	_ = os.Remove(tmpPath)
	f, err := os.OpenFile(tmpPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return nil, fmt.Errorf("create temp profile %s: %w", tmpPath, err)
	}
	if runtime.GOOS != "windows" {
		_ = os.Chmod(tmpPath, 0o600)
	}
	return f, nil
}

func finalizePrivateProfileFile(f *os.File, tmpPath, finalPath, kind string) (ProfileFile, error) {
	if err := f.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return ProfileFile{}, fmt.Errorf("close profile %s: %w", kind, err)
	}
	if runtime.GOOS != "windows" {
		_ = os.Chmod(tmpPath, 0o600)
	}
	if err := os.Rename(tmpPath, finalPath); err != nil {
		_ = os.Remove(tmpPath)
		return ProfileFile{}, fmt.Errorf("rename profile %s: %w", kind, err)
	}
	fi, err := os.Stat(finalPath)
	if err != nil {
		return ProfileFile{}, err
	}
	return ProfileFile{
		Kind:      kind,
		Path:      finalPath,
		SizeBytes: fi.Size(),
	}, nil
}
