package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"time"

	"github.com/yeisme/clavis/internal/bridge"
	"github.com/yeisme/clavis/internal/capture"
	"github.com/yeisme/clavis/internal/diag"
	"github.com/yeisme/clavis/internal/storage"
	"github.com/yeisme/clavis/internal/telemetry"
)

var (
	uninstallLaunchAgentFn = bridge.UninstallLaunchAgent
	newRecorderFn          = capture.NewRecorder
	transcodeMP4Fn         = capture.TranscodeMP4
	transcodeGIFFn         = capture.TranscodeGIF
)

func runDoctorCommand(stdout, stderr io.Writer, configDir, dataDir string, jsonOutput bool, args []string) error {
	if len(args) != 0 {
		return usageError(stderr)
	}
	report := diag.BuildDoctorReport(context.Background(), diag.DoctorOptions{
		ConfigDir:        configDir,
		DataDir:          dataDir,
		LogDir:           diag.DefaultLogDir(),
		ProbePermissions: true,
	})
	if jsonOutput {
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(report)
	}
	fmt.Fprintf(stdout, "Clavis doctor (%s/%s)\n", report.OS, report.Arch)
	fmt.Fprintf(stdout, "config dir: %s (loaded=%v errors=%d warnings=%d)\n",
		report.ConfigDir, report.ConfigLoaded, len(report.ConfigErrors), len(report.ConfigWarnings))
	fmt.Fprintf(stdout, "data dir: %s\n", report.DataDir)
	fmt.Fprintf(stdout, "permissions: ax=%v input=%v screen=%v granted=%v\n",
		report.Permissions.Accessibility, report.Permissions.InputMonitoring,
		report.Permissions.ScreenRecording, report.Permissions.Granted)
	fmt.Fprintf(stdout, "ai profile: %s (%s / %s) key_source=%s\n",
		report.AI.ActiveProfile, report.AI.Provider, report.AI.Model, report.AI.KeySource)
	fmt.Fprintf(stdout, "logs: dir=%s recent_crash=%v\n", report.Logs.LogDir, report.Logs.RecentCrash)
	for _, db := range report.Databases {
		fmt.Fprintf(stdout, "db: %s exists=%v schema=%d err=%q\n", db.Name, db.Exists, db.SchemaVersion, db.Error)
	}
	return nil
}

func runDiagCommand(stdout, stderr io.Writer, configDir, dataDir string, jsonOutput bool, args []string) error {
	if len(args) == 0 {
		return usageError(stderr)
	}
	switch args[0] {
	case "export":
		return runDiagExportCommand(stdout, configDir, dataDir, jsonOutput, args[1:])
	case "profile":
		return runDiagProfileCommand(stdout, jsonOutput, args[1:])
	default:
		return usageError(stderr)
	}
}

func runDiagExportCommand(stdout io.Writer, configDir, dataDir string, jsonOutput bool, rest []string) error {
	var outPath string
	for i := 0; i < len(rest); i++ {
		arg := rest[i]
		switch {
		case arg == "-o" || arg == "--output":
			if i+1 >= len(rest) || strings.TrimSpace(rest[i+1]) == "" {
				return &cliExitError{code: exitCodeUsage, err: errors.New("diag export: -o/--output requires a file path")}
			}
			outPath = rest[i+1]
			i++
		case strings.HasPrefix(arg, "--output="):
			outPath = strings.TrimPrefix(arg, "--output=")
			if strings.TrimSpace(outPath) == "" {
				return &cliExitError{code: exitCodeUsage, err: errors.New("diag export: --output requires a file path")}
			}
		default:
			return &cliExitError{code: exitCodeUsage, err: fmt.Errorf("diag export: unexpected argument %q", arg)}
		}
	}
	res, err := diag.ExportDiagnosticBundle(context.Background(), diag.BundleOptions{
		ConfigDir:        configDir,
		DataDir:          dataDir,
		LogDir:           diag.DefaultLogDir(),
		OutputPath:       outPath,
		ProbePermissions: true,
	})
	if err != nil {
		return &cliExitError{code: exitCodeTransport, err: err}
	}
	if jsonOutput {
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(res)
	}
	_, err = fmt.Fprintf(stdout, "diagnostic bundle written: %s (%d bytes)\n", res.OutputPath, res.SizeBytes)
	return err
}

func runDiagProfileCommand(stdout io.Writer, jsonOutput bool, rest []string) error {
	opts := diag.ProfileOptions{
		CPUDuration: 2 * time.Second,
	}
	explicitKinds := false
	for i := 0; i < len(rest); i++ {
		arg := rest[i]
		switch {
		case arg == "--out" || arg == "-o":
			if i+1 >= len(rest) || strings.TrimSpace(rest[i+1]) == "" {
				return &cliExitError{code: exitCodeUsage, err: errors.New("diag profile: --out requires a directory")}
			}
			opts.OutDir = rest[i+1]
			i++
		case strings.HasPrefix(arg, "--out="):
			opts.OutDir = strings.TrimPrefix(arg, "--out=")
			if strings.TrimSpace(opts.OutDir) == "" {
				return &cliExitError{code: exitCodeUsage, err: errors.New("diag profile: --out requires a directory")}
			}
		case arg == "--cpu":
			if i+1 >= len(rest) || strings.TrimSpace(rest[i+1]) == "" {
				return &cliExitError{code: exitCodeUsage, err: errors.New("diag profile: --cpu requires a duration")}
			}
			dur, err := time.ParseDuration(rest[i+1])
			if err != nil || dur < 0 || dur > 60*time.Second {
				return &cliExitError{code: exitCodeUsage, err: fmt.Errorf("diag profile: invalid --cpu duration %q (must be 0..60s)", rest[i+1])}
			}
			opts.CPUDuration = dur
			i++
		case strings.HasPrefix(arg, "--cpu="):
			raw := strings.TrimPrefix(arg, "--cpu=")
			dur, err := time.ParseDuration(raw)
			if err != nil || dur < 0 || dur > 60*time.Second {
				return &cliExitError{code: exitCodeUsage, err: fmt.Errorf("diag profile: invalid --cpu duration %q (must be 0..60s)", raw)}
			}
			opts.CPUDuration = dur
		case arg == "--no-cpu":
			opts.CPUDuration = 0
		case arg == "--heap":
			opts.IncludeHeap = true
			explicitKinds = true
		case arg == "--allocs":
			opts.IncludeAllocs = true
			explicitKinds = true
		case arg == "--goroutine":
			opts.IncludeGoroutine = true
			explicitKinds = true
		case arg == "--block":
			opts.IncludeBlock = true
			explicitKinds = true
		case arg == "--mutex":
			opts.IncludeMutex = true
			explicitKinds = true
		default:
			return &cliExitError{code: exitCodeUsage, err: fmt.Errorf("diag profile: unexpected argument %q", arg)}
		}
	}
	if !explicitKinds {
		opts.IncludeHeap = true
		opts.IncludeAllocs = true
		opts.IncludeGoroutine = true
	}
	res, err := diag.ExportProfiles(context.Background(), opts)
	if err != nil {
		return &cliExitError{code: exitCodeTransport, err: err}
	}
	if jsonOutput {
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(res)
	}
	_, err = fmt.Fprintf(stdout, "profiles written to %s (count=%d duration_ms=%d)\n", res.Dir, len(res.Files), res.DurationMs)
	return err
}

func runBackupCommand(stdout, _ io.Writer, configDir, dataDir string, jsonOutput bool, args []string) error {
	var outDir string
	includeSecrets := false
	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch {
		case arg == "--out":
			if i+1 >= len(args) || strings.TrimSpace(args[i+1]) == "" {
				return &cliExitError{code: exitCodeUsage, err: errors.New("backup: --out requires a directory")}
			}
			outDir = args[i+1]
			i++
		case strings.HasPrefix(arg, "--out="):
			outDir = strings.TrimPrefix(arg, "--out=")
			if strings.TrimSpace(outDir) == "" {
				return &cliExitError{code: exitCodeUsage, err: errors.New("backup: --out requires a directory")}
			}
		case arg == "--include-secrets":
			includeSecrets = true
		default:
			return &cliExitError{code: exitCodeUsage, err: fmt.Errorf("backup: unexpected argument %q", arg)}
		}
	}
	res, err := diag.CreateBackup(context.Background(), diag.BackupOptions{
		ConfigDir:      configDir,
		DataDir:        dataDir,
		OutDir:         outDir,
		IncludeSecrets: includeSecrets,
	})
	if err != nil {
		return &cliExitError{code: exitCodeTransport, err: err}
	}
	if jsonOutput {
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(res)
	}
	_, err = fmt.Fprintf(stdout, "backup written: %s (files=%d excluded_secrets=%d)\n",
		res.BackupDir, len(res.Manifest.Files), len(res.Manifest.ExcludedSecrets))
	return err
}

func runRestoreCommand(stdout, _ io.Writer, configDir, dataDir string, jsonOutput bool, args []string) error {
	var fromDir string
	dryRun := false
	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch {
		case arg == "--from":
			if i+1 >= len(args) || strings.TrimSpace(args[i+1]) == "" {
				return &cliExitError{code: exitCodeUsage, err: errors.New("restore: --from requires a backup directory")}
			}
			fromDir = args[i+1]
			i++
		case strings.HasPrefix(arg, "--from="):
			fromDir = strings.TrimPrefix(arg, "--from=")
			if strings.TrimSpace(fromDir) == "" {
				return &cliExitError{code: exitCodeUsage, err: errors.New("restore: --from requires a backup directory")}
			}
		case arg == "--dry-run":
			dryRun = true
		default:
			return &cliExitError{code: exitCodeUsage, err: fmt.Errorf("restore: unexpected argument %q", arg)}
		}
	}
	if strings.TrimSpace(fromDir) == "" {
		return &cliExitError{code: exitCodeUsage, err: errors.New("restore requires --from DIR")}
	}
	res, err := diag.RestoreBackup(context.Background(), diag.RestoreOptions{
		BackupDir: fromDir,
		ConfigDir: configDir,
		DataDir:   dataDir,
		DryRun:    dryRun,
	})
	if err != nil {
		return &cliExitError{code: exitCodeProtocol, err: err}
	}
	if jsonOutput {
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(res)
	}
	_, err = fmt.Fprintf(stdout, "restore ok (dry_run=%v verified_files=%d restored=%d)\n",
		res.DryRun, res.VerifiedFiles, len(res.RestoredPaths))
	return err
}

func runUninstallCommand(stdout, _ io.Writer, configDir, dataDir string, jsonOutput bool, args []string) error {
	purgeData := false
	dryRun := false
	var backupDir string
	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch {
		case arg == "--purge-data":
			purgeData = true
		case arg == "--dry-run":
			dryRun = true
		case arg == "--backup-dir":
			if i+1 >= len(args) || strings.TrimSpace(args[i+1]) == "" {
				return &cliExitError{code: exitCodeUsage, err: errors.New("uninstall: --backup-dir requires a directory")}
			}
			backupDir = args[i+1]
			i++
		case strings.HasPrefix(arg, "--backup-dir="):
			backupDir = strings.TrimPrefix(arg, "--backup-dir=")
			if strings.TrimSpace(backupDir) == "" {
				return &cliExitError{code: exitCodeUsage, err: errors.New("uninstall: --backup-dir requires a directory")}
			}
		default:
			return &cliExitError{code: exitCodeUsage, err: fmt.Errorf("uninstall: unexpected argument %q", arg)}
		}
	}
	res, err := diag.RunUninstall(context.Background(), diag.UninstallOptions{
		ConfigDir:            configDir,
		DataDir:              dataDir,
		LogDir:               diag.DefaultLogDir(),
		CacheDir:             diag.DefaultCacheDir(),
		PurgeData:            purgeData,
		BackupDir:            backupDir,
		DryRun:               dryRun,
		UninstallLaunchAgent: uninstallLaunchAgentFn,
	})
	if err != nil {
		return &cliExitError{code: exitCodeTransport, err: err}
	}
	if jsonOutput {
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(res)
	}
	for _, act := range res.Actions {
		fmt.Fprintln(stdout, act)
	}
	for _, guide := range res.TCCGuidance {
		fmt.Fprintln(stdout, guide)
	}
	return nil
}

type dbCheckResult struct {
	OK    bool   `json:"ok"`
	Path  string `json:"path"`
	Error string `json:"error,omitempty"`
}

type dbCompactResult struct {
	Path           string                 `json:"path"`
	CheckpointBusy int64                  `json:"checkpointBusy"`
	CheckpointLog  int64                  `json:"checkpointLogFrames"`
	Checkpointed   int64                  `json:"checkpointedFrames"`
	Optimized      bool                   `json:"optimized"`
	Vacuumed       bool                   `json:"vacuumed"`
	OrphanGC       storage.OrphanGCResult `json:"orphanGc"`
}

func openExistingDBPool(ctx context.Context, dataDir string, readOnlyReaders int) (string, *storage.DBPool, error) {
	dbPath := filepath.Join(dataDir, "clipboard.db")
	info, err := os.Stat(dbPath)
	if err != nil || info.IsDir() {
		return dbPath, nil, &cliExitError{code: exitCodeNotReady, err: fmt.Errorf("db not found: %s", dbPath)}
	}
	pool, err := storage.OpenDBPool(ctx, storage.DBPoolOptions{
		Path:       dbPath,
		MaxReaders: readOnlyReaders,
	})
	if err != nil {
		return dbPath, nil, &cliExitError{code: exitCodeTransport, err: fmt.Errorf("open db pool: %w", err)}
	}
	return dbPath, pool, nil
}

func runDBCommand(stdout, stderr io.Writer, dataDir string, jsonOutput bool, args []string) error {
	if len(args) == 0 {
		return usageError(stderr)
	}
	ctx := context.Background()
	switch args[0] {
	case "stats":
		if len(args) != 1 {
			return usageError(stderr)
		}
		_, pool, err := openExistingDBPool(ctx, dataDir, 1)
		if err != nil {
			return err
		}
		defer func() { _ = pool.Close() }()
		stats, err := pool.InspectStats(ctx)
		if err != nil {
			return &cliExitError{code: exitCodeTransport, err: err}
		}
		if jsonOutput {
			return encodeJSON(stdout, stats)
		}
		_, err = fmt.Fprintf(stdout, "path=%s\tschema=%d\tdb_bytes=%d\twal_bytes=%d\tfreelist=%d\treaders=%d\treads=%d\twrites=%d\tslow=%d\n",
			stats.Path, stats.SchemaVersion, stats.DBSizeBytes, stats.WALSizeBytes, stats.FreelistCount,
			stats.ReaderCount, stats.TotalReads, stats.TotalWrites, stats.SlowQueries)
		return err

	case "check":
		if len(args) != 1 {
			return usageError(stderr)
		}
		dbPath, pool, err := openExistingDBPool(ctx, dataDir, 1)
		if err != nil {
			return err
		}
		defer func() { _ = pool.Close() }()
		checkErr := pool.QuickCheck(ctx)
		res := dbCheckResult{OK: checkErr == nil, Path: dbPath}
		if checkErr != nil {
			res.Error = checkErr.Error()
		}
		if jsonOutput {
			_ = encodeJSON(stdout, res)
		} else {
			_, _ = fmt.Fprintf(stdout, "ok=%v\tpath=%s\terror=%q\n", res.OK, res.Path, res.Error)
		}
		if checkErr != nil {
			return &cliExitError{code: exitCodeProtocol, err: checkErr}
		}
		return nil

	case "compact":
		vacuum := false
		grace := 10 * time.Minute
		rest := args[1:]
		for i := 0; i < len(rest); i++ {
			arg := rest[i]
			switch {
			case arg == "--vacuum":
				vacuum = true
			case arg == "--grace":
				if i+1 >= len(rest) || strings.TrimSpace(rest[i+1]) == "" {
					return &cliExitError{code: exitCodeUsage, err: errors.New("db compact: --grace requires a duration")}
				}
				d, dErr := time.ParseDuration(rest[i+1])
				if dErr != nil || d < 0 {
					return &cliExitError{code: exitCodeUsage, err: fmt.Errorf("db compact: invalid --grace %q", rest[i+1])}
				}
				grace = d
				i++
			case strings.HasPrefix(arg, "--grace="):
				raw := strings.TrimPrefix(arg, "--grace=")
				d, dErr := time.ParseDuration(raw)
				if dErr != nil || d < 0 {
					return &cliExitError{code: exitCodeUsage, err: fmt.Errorf("db compact: invalid --grace %q", raw)}
				}
				grace = d
			default:
				return &cliExitError{code: exitCodeUsage, err: fmt.Errorf("db compact: unexpected argument %q", arg)}
			}
		}
		dbPath, pool, err := openExistingDBPool(ctx, dataDir, 1)
		if err != nil {
			return err
		}
		defer func() { _ = pool.Close() }()

		busy, logFrames, checkpointed, err := pool.Checkpoint(ctx, storage.CheckpointTruncate)
		if err != nil {
			return &cliExitError{code: exitCodeTransport, err: err}
		}
		if err := pool.Optimize(ctx); err != nil {
			return &cliExitError{code: exitCodeTransport, err: err}
		}
		if vacuum {
			if err := pool.IncrementalVacuum(ctx, 256); err != nil {
				return &cliExitError{code: exitCodeTransport, err: err}
			}
		}
		var gcTotal storage.OrphanGCResult
		for _, sub := range []string{"clipboard-media", "media"} {
			dir := filepath.Join(dataDir, sub)
			if info, sErr := os.Stat(dir); sErr != nil || !info.IsDir() {
				continue
			}
			r, gcErr := storage.ReconcileOrphanMedia(ctx, pool, dir, grace)
			if gcErr != nil {
				return &cliExitError{code: exitCodeTransport, err: gcErr}
			}
			gcTotal.ScannedFiles += r.ScannedFiles
			gcTotal.RemovedFiles += r.RemovedFiles
			gcTotal.ReclaimedBytes += r.ReclaimedBytes
		}
		out := dbCompactResult{
			Path:           dbPath,
			CheckpointBusy: busy,
			CheckpointLog:  logFrames,
			Checkpointed:   checkpointed,
			Optimized:      true,
			Vacuumed:       vacuum,
			OrphanGC:       gcTotal,
		}
		if jsonOutput {
			return encodeJSON(stdout, out)
		}
		_, err = fmt.Fprintf(stdout, "path=%s\tcheckpointed=%d/%d\tvacuumed=%v\tgc_removed=%d\tgc_reclaimed=%d\n",
			out.Path, out.Checkpointed, out.CheckpointLog, out.Vacuumed, out.OrphanGC.RemovedFiles, out.OrphanGC.ReclaimedBytes)
		return err

	default:
		return usageError(stderr)
	}
}

func runTopCommand(stdout, _ io.Writer, dataDir string, jsonOutput bool, args []string) error {
	var watchDur time.Duration
	interval := time.Second
	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch {
		case arg == "--watch":
			if i+1 >= len(args) || strings.TrimSpace(args[i+1]) == "" {
				return &cliExitError{code: exitCodeUsage, err: errors.New("top: --watch requires a duration")}
			}
			d, err := time.ParseDuration(args[i+1])
			if err != nil || d < 0 {
				return &cliExitError{code: exitCodeUsage, err: fmt.Errorf("top: invalid --watch %q", args[i+1])}
			}
			watchDur = d
			i++
		case strings.HasPrefix(arg, "--watch="):
			raw := strings.TrimPrefix(arg, "--watch=")
			d, err := time.ParseDuration(raw)
			if err != nil || d < 0 {
				return &cliExitError{code: exitCodeUsage, err: fmt.Errorf("top: invalid --watch %q", raw)}
			}
			watchDur = d
		case arg == "--interval":
			if i+1 >= len(args) || strings.TrimSpace(args[i+1]) == "" {
				return &cliExitError{code: exitCodeUsage, err: errors.New("top: --interval requires a duration")}
			}
			d, err := time.ParseDuration(args[i+1])
			if err != nil || d <= 0 {
				return &cliExitError{code: exitCodeUsage, err: fmt.Errorf("top: invalid --interval %q", args[i+1])}
			}
			interval = d
			i++
		case strings.HasPrefix(arg, "--interval="):
			raw := strings.TrimPrefix(arg, "--interval=")
			d, err := time.ParseDuration(raw)
			if err != nil || d <= 0 {
				return &cliExitError{code: exitCodeUsage, err: fmt.Errorf("top: invalid --interval %q", raw)}
			}
			interval = d
		default:
			return &cliExitError{code: exitCodeUsage, err: fmt.Errorf("top: unexpected argument %q", arg)}
		}
	}

	collector := telemetry.NewCollector(telemetry.CollectorOptions{})
	dbPath := filepath.Join(dataDir, "clipboard.db")
	if info, err := os.Stat(dbPath); err == nil && !info.IsDir() {
		if pool, openErr := storage.OpenDBPool(context.Background(), storage.DBPoolOptions{
			Path:       dbPath,
			MaxReaders: 1,
		}); openErr == nil {
			defer func() { _ = pool.Close() }()
			collector.SetDBProvider(func(dCtx context.Context) (telemetry.DBMetricsSummary, error) {
				st, sErr := pool.InspectStats(dCtx)
				if sErr != nil {
					return telemetry.DBMetricsSummary{}, sErr
				}
				return telemetry.DBMetricsSummary{
					Path:          st.Path,
					SchemaVersion: st.SchemaVersion,
					DBSizeBytes:   st.DBSizeBytes,
					WALSizeBytes:  st.WALSizeBytes,
					FreelistCount: st.FreelistCount,
					ReaderCount:   st.ReaderCount,
					TotalReads:    st.TotalReads,
					TotalWrites:   st.TotalWrites,
					SlowQueries:   st.SlowQueries,
				}, nil
			})
		}
	}

	emitSample := func() error {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		snap := collector.Snapshot(ctx)
		cancel()
		if jsonOutput {
			return json.NewEncoder(stdout).Encode(snap)
		}
		dbSchema := 0
		var dbBytes int64
		if snap.DB != nil {
			dbSchema = snap.DB.SchemaVersion
			dbBytes = snap.DB.DBSizeBytes
		}
		_, err := fmt.Fprintf(stdout, "alloc_mb=%.2f\tsys_mb=%.2f\tgoal_mb=%.2f\tgc_p99_us=%.1f\tgoroutines=%d\tleak=%v\tdb_schema=%d\tdb_bytes=%d\n",
			snap.Runtime.AllocMB, snap.Runtime.SysMB, snap.Runtime.HeapGoalMB,
			snap.Runtime.GCPauseP99Us, snap.Runtime.NumGoroutine, snap.Sentinel.LeakSuspected,
			dbSchema, dbBytes)
		return err
	}

	if err := emitSample(); err != nil {
		return err
	}
	if watchDur <= 0 {
		return nil
	}

	deadline := time.NewTimer(watchDur)
	ticker := time.NewTicker(interval)
	defer deadline.Stop()
	defer ticker.Stop()
	for {
		select {
		case <-deadline.C:
			return nil
		case <-ticker.C:
			if err := emitSample(); err != nil {
				return err
			}
		}
	}
}

type recordCLIOutput struct {
	Path           string `json:"path"`
	Format         string `json:"format"`
	Mode           string `json:"mode"`
	DurationMs     int64  `json:"durationMs"`
	SizeBytes      int64  `json:"sizeBytes"`
	Cancelled      bool   `json:"cancelled"`
	Warning        string `json:"warning,omitempty"`
	TranscodeError string `json:"transcodeError,omitempty"`
}

func runRecordCommand(stdout, _ io.Writer, _ string, jsonOutput bool, args []string) error {
	mode := capture.RecordModeFull
	duration := 5 * time.Second
	outPath := ""
	format := "mov"
	includeAudio := false
	showClicks := false

	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch {
		case arg == "--mode":
			if i+1 >= len(args) {
				return &cliExitError{code: exitCodeUsage, err: errors.New("record: --mode requires area|window|full")}
			}
			mode = capture.RecordMode(strings.ToLower(strings.TrimSpace(args[i+1])))
			i++
		case strings.HasPrefix(arg, "--mode="):
			mode = capture.RecordMode(strings.ToLower(strings.TrimSpace(strings.TrimPrefix(arg, "--mode="))))
		case arg == "--duration":
			if i+1 >= len(args) {
				return &cliExitError{code: exitCodeUsage, err: errors.New("record: --duration requires a duration")}
			}
			d, err := time.ParseDuration(args[i+1])
			if err != nil || d < 0 {
				return &cliExitError{code: exitCodeUsage, err: fmt.Errorf("record: invalid --duration %q", args[i+1])}
			}
			duration = d
			i++
		case strings.HasPrefix(arg, "--duration="):
			raw := strings.TrimPrefix(arg, "--duration=")
			d, err := time.ParseDuration(raw)
			if err != nil || d < 0 {
				return &cliExitError{code: exitCodeUsage, err: fmt.Errorf("record: invalid --duration %q", raw)}
			}
			duration = d
		case arg == "--out" || arg == "-o":
			if i+1 >= len(args) || strings.TrimSpace(args[i+1]) == "" {
				return &cliExitError{code: exitCodeUsage, err: errors.New("record: --out requires a file path")}
			}
			outPath = args[i+1]
			i++
		case strings.HasPrefix(arg, "--out="):
			outPath = strings.TrimPrefix(arg, "--out=")
			if strings.TrimSpace(outPath) == "" {
				return &cliExitError{code: exitCodeUsage, err: errors.New("record: --out requires a file path")}
			}
		case arg == "--format":
			if i+1 >= len(args) {
				return &cliExitError{code: exitCodeUsage, err: errors.New("record: --format requires mov|mp4|gif")}
			}
			format = strings.ToLower(strings.TrimSpace(args[i+1]))
			i++
		case strings.HasPrefix(arg, "--format="):
			format = strings.ToLower(strings.TrimSpace(strings.TrimPrefix(arg, "--format=")))
		case arg == "--audio":
			includeAudio = true
		case arg == "--clicks":
			showClicks = true
		default:
			return &cliExitError{code: exitCodeUsage, err: fmt.Errorf("record: unexpected argument %q", arg)}
		}
	}

	switch mode {
	case capture.RecordModeArea, capture.RecordModeWindow, capture.RecordModeFull:
	default:
		return &cliExitError{code: exitCodeUsage, err: fmt.Errorf("record: invalid --mode %q (want area|window|full)", mode)}
	}
	switch format {
	case "mov", "mp4", "gif":
	default:
		return &cliExitError{code: exitCodeUsage, err: fmt.Errorf("record: invalid --format %q (want mov|mp4|gif)", format)}
	}

	rec := newRecorderFn()
	if rec == nil {
		return &cliExitError{code: exitCodeTransport, err: capture.ErrCaptureUnavailable}
	}
	sigCtx, cancel := signal.NotifyContext(context.Background(), os.Interrupt)
	defer cancel()

	movOut := outPath
	if (format == "mp4" || format == "gif") && movOut != "" {
		ext := filepath.Ext(movOut)
		if !strings.EqualFold(ext, ".mov") {
			movOut = strings.TrimSuffix(movOut, ext) + ".mov"
		}
	}
	if _, err := rec.Start(sigCtx, capture.RecordOptions{
		Mode:         mode,
		OutputPath:   movOut,
		IncludeAudio: includeAudio,
		ShowClicks:   showClicks,
		MaxDuration:  duration,
	}); err != nil {
		return &cliExitError{code: exitCodeTransport, err: err}
	}

	if duration > 0 {
		t := time.NewTimer(duration)
		select {
		case <-t.C:
		case <-sigCtx.Done():
		}
		t.Stop()
	} else {
		<-sigCtx.Done()
	}

	res, err := rec.Stop(context.Background())
	if err != nil {
		return &cliExitError{code: exitCodeTransport, err: err}
	}

	finalPath := res.Path
	finalFormat := "mov"
	var warning string
	var transErrText string
	if !res.Cancelled && res.Path != "" && (format == "mp4" || format == "gif") {
		targetPath := strings.TrimSuffix(res.Path, filepath.Ext(res.Path)) + "." + format
		if outPath != "" && strings.EqualFold(filepath.Ext(outPath), "."+format) {
			targetPath = outPath
		}
		var tErr error
		if format == "mp4" {
			tErr = transcodeMP4Fn(context.Background(), nil, res.Path, targetPath, capture.TranscodeMP4Options{})
		} else {
			tErr = transcodeGIFFn(context.Background(), nil, res.Path, targetPath, capture.TranscodeGIFOptions{})
		}
		if tErr == nil {
			finalPath = targetPath
			finalFormat = format
			if fi, sErr := os.Stat(finalPath); sErr == nil {
				res.SizeBytes = fi.Size()
			}
		} else {
			transErrText = tErr.Error()
			warning = fmt.Sprintf("transcode to %s failed; kept raw .mov recording", format)
		}
	}

	out := recordCLIOutput{
		Path:           finalPath,
		Format:         finalFormat,
		Mode:           string(mode),
		DurationMs:     res.DurationMs,
		SizeBytes:      res.SizeBytes,
		Cancelled:      res.Cancelled,
		Warning:        warning,
		TranscodeError: transErrText,
	}
	if jsonOutput {
		return encodeJSON(stdout, out)
	}
	_, err = fmt.Fprintf(stdout, "path=%s\tformat=%s\tmode=%s\tduration_ms=%d\tsize_bytes=%d\tcancelled=%v\n",
		out.Path, out.Format, out.Mode, out.DurationMs, out.SizeBytes, out.Cancelled)
	return err
}
