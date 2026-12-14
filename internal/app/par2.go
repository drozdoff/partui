package app

import (
	"context"
	"log/slog"

	"partui/internal/par2"
)

// Par2Runner is the interface over PAR2 create/verify/repair operations. It
// is defined here, at the consumer side, so tests can substitute a fake
// instead of running the real implementation. The interface carries only
// partui types and contexts — gopar is gone from the runtime entirely
// (stage 2 of plans/streaming_file.md); it stays a test-only oracle for
// internal/par2.
type Par2Runner interface {
	Create(ctx context.Context, parPath string, files []string, opts par2.CreateOptions) error
	Verify(ctx context.Context, parPath string, opts par2.VerifyOptions) (par2.VerifyResult, error)
	Repair(ctx context.Context, parPath string, opts par2.RepairOptions) (par2.RepairResult, error)
}

// defaultRunner is the production runner: all operations are the streaming
// implementations from internal/par2 (memory O(sliceByteCount), ctx-aware).
type defaultRunner struct{}

func (defaultRunner) Create(ctx context.Context, parPath string, files []string, opts par2.CreateOptions) error {
	return par2.CreateStream(ctx, parPath, files, opts)
}

func (defaultRunner) Verify(ctx context.Context, parPath string, opts par2.VerifyOptions) (par2.VerifyResult, error) {
	results, err := par2.VerifyStream(ctx, parPath, opts.Delegate)
	if err != nil {
		return par2.VerifyResult{}, err
	}
	for _, r := range results {
		if r.RepairNeeded {
			return par2.VerifyResult{RepairNeeded: true}, nil
		}
	}
	return par2.VerifyResult{}, nil
}

func (defaultRunner) Repair(ctx context.Context, parPath string, opts par2.RepairOptions) (par2.RepairResult, error) {
	return par2.RepairStream(ctx, parPath, opts)
}

// The progress delegates write the raw snapshots into the tracker and keep
// the Debug log — the UI samples the tracker on the spinner tick, never
// through messages (plans/progress_ui.md §2).

// verifyProgressDelegate routes the verify scan into the tracker; the
// log-only stub of plans/streaming_file.md §5.5 is retired.
type verifyProgressDelegate struct {
	tracker *progressTracker
	key     taskKey
	logger  *slog.Logger
}

func (l verifyProgressDelegate) OnProgress(doneBytes, totalBytes int64) {
	l.tracker.set(l.key, progressSnapshot{
		phase:      phaseVerify,
		doneBytes:  doneBytes,
		totalBytes: totalBytes,
	})
	l.logger.Debug("PAR2 verification progress",
		slog.String("par2_file", l.key.name),
		slog.Int64("done_bytes", doneBytes),
		slog.Int64("total_bytes", totalBytes))
}

// createProgressDelegate routes the create pass B into the tracker.
type createProgressDelegate struct {
	tracker *progressTracker
	key     taskKey
	logger  *slog.Logger
}

func (l createProgressDelegate) OnProgress(doneBytes, totalBytes int64) {
	phase := phaseCreate
	if totalBytes > 0 && doneBytes >= totalBytes {
		// pass B is complete: the volumes are written now and this
		// delegate sees no more calls, so the row switches to the
		// volumes phase without a bar (plans/progress_ui.md §5 step 6)
		phase = phaseCreateVolumes
	}
	l.tracker.set(l.key, progressSnapshot{
		phase:      phase,
		doneBytes:  doneBytes,
		totalBytes: totalBytes,
	})
	l.logger.Debug("PAR2 creation progress",
		slog.String("par2_file", l.key.name),
		slog.Int64("done_bytes", doneBytes),
		slog.Int64("total_bytes", totalBytes))
}

// repairProgressDelegate routes both repair phases into the tracker: the
// verify-style scan in bytes, the file reassembly in files
// (plans/repair.md §4, plans/progress_ui.md §3).
type repairProgressDelegate struct {
	tracker *progressTracker
	key     taskKey
	logger  *slog.Logger
}

func (l repairProgressDelegate) OnScanProgress(doneBytes, totalBytes int64) {
	l.tracker.set(l.key, progressSnapshot{
		phase:      phaseRepairScan,
		doneBytes:  doneBytes,
		totalBytes: totalBytes,
	})
	l.logger.Debug("PAR2 repair scan progress",
		slog.String("par2_file", l.key.name),
		slog.Int64("done_bytes", doneBytes),
		slog.Int64("total_bytes", totalBytes))
}

func (l repairProgressDelegate) OnWriteProgress(done, total int) {
	l.tracker.set(l.key, progressSnapshot{
		phase:           phaseRepairWrite,
		writeFilesDone:  done,
		writeFilesTotal: total,
	})
	l.logger.Debug("PAR2 repair write progress",
		slog.String("par2_file", l.key.name),
		slog.Int("done_files", done),
		slog.Int("total_files", total))
}
