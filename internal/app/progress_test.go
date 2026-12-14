package app

import (
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/charmbracelet/bubbles/list"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"partui/internal/index"
)

// --- tracker ---

func TestProgressTracker_AddDuplicateSilentlyIgnored(t *testing.T) {
	tr := newProgressTracker()
	key := newTaskKey("/d", "a.par2")

	assert.True(t, tr.add(key))
	assert.False(t, tr.add(key), "a duplicate launch must be a no-op")

	tr.set(key, progressSnapshot{phase: phaseVerify, doneBytes: 1, totalBytes: 2})
	snap, ok := tr.get(key)
	require.True(t, ok)
	assert.Equal(t, phaseVerify, snap.phase)
	assert.Equal(t, int64(1), snap.doneBytes)

	tr.remove(key)
	_, ok = tr.get(key)
	assert.False(t, ok)

	// a late delegate write after the task ended must be discarded, not panic
	assert.NotPanics(t, func() { tr.set(key, progressSnapshot{phase: phaseVerify}) })
}

func TestProgressTracker_Concurrent(t *testing.T) {
	tr := newProgressTracker()
	key := newTaskKey("/d", "a.par2")
	tr.add(key)

	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 1000; j++ {
				tr.set(key, progressSnapshot{phase: phaseVerify, doneBytes: int64(j)})
				tr.get(key)
			}
		}()
	}
	wg.Wait()

	snap, ok := tr.get(key)
	require.True(t, ok)
	assert.Equal(t, int64(999), snap.doneBytes)
}

func TestProgressTracker_KeysSorted(t *testing.T) {
	tr := newProgressTracker()
	tr.add(newTaskKey("/b", "z.par2"))
	tr.add(newTaskKey("/a", "b.par2"))
	tr.add(newTaskKey("/a", "a.par2"))

	ks := tr.keys()
	require.Len(t, ks, 3)
	assert.Equal(t, newTaskKey("/a", "a.par2"), ks[0])
	assert.Equal(t, newTaskKey("/a", "b.par2"), ks[1])
	assert.Equal(t, newTaskKey("/b", "z.par2"), ks[2])
}

// --- formatting ---

func TestRenderBar(t *testing.T) {
	assert.Equal(t, "▱▱▱▱▱▱▱▱▱▱", renderBar(0, 10))
	assert.Equal(t, "▰▰▰▰▰▰▱▱▱▱", renderBar(0.63, 10))
	assert.Equal(t, "▰▰▰▰▰▰▰▰▰▰", renderBar(1, 10))
	assert.Equal(t, "▰▰▰▰▰▰▰▰▰▰", renderBar(1.5, 10), "clamped")
	assert.Equal(t, "▱▱▱▱", renderBar(-1, 4), "clamped")
	assert.Equal(t, "▰▰▰▱▱▱", renderBar(0.5, 6))
}

func TestFormatSpeed(t *testing.T) {
	assert.Empty(t, formatSpeed(0))
	assert.Empty(t, formatSpeed(500), "sub-KB speeds are hidden")
	assert.Equal(t, formatFileSize(84<<20)+"/s", formatSpeed(84 << 20))
}

func TestFormatETA(t *testing.T) {
	assert.Empty(t, formatETA(0), "unknown ETA is hidden")
	assert.Equal(t, "00:42", formatETA(42*time.Second))
	assert.Equal(t, "03:11", formatETA(3*time.Minute+11*time.Second))
	assert.Equal(t, "1:01:01", formatETA(time.Hour+time.Minute+time.Second))
}

// --- meta candidates ---

func verifyView(done, total int64, speed float64, eta time.Duration) progressView {
	return progressView{
		snap:  progressSnapshot{phase: phaseVerify, doneBytes: done, totalBytes: total},
		speed: speed,
		eta:   eta,
	}
}

func TestProgressMetaCandidates_Queued(t *testing.T) {
	cands := progressMetaCandidates(progressView{snap: progressSnapshot{phase: phaseQueued}})
	assert.Equal(t, []string{"queued"}, cands)
}

func TestProgressMetaCandidates_CreateVolumes(t *testing.T) {
	cands := progressMetaCandidates(progressView{snap: progressSnapshot{phase: phaseCreateVolumes}})
	assert.Equal(t, []string{"create ▸ volumes"}, cands)
}

func TestProgressMetaCandidates_RepairWrite(t *testing.T) {
	pv := progressView{snap: progressSnapshot{phase: phaseRepairWrite, writeFilesDone: 2, writeFilesTotal: 5}}
	cands := progressMetaCandidates(pv)
	require.NotEmpty(t, cands)
	assert.Equal(t, "repair ▸ write 2/5 files", cands[0])
	assert.Equal(t, "2/5 files", cands[len(cands)-1])
	assert.NotContains(t, cands[0], "▰", "the file phase has no bar")
}

func TestProgressMetaCandidates_VerifyRichestToPoorest(t *testing.T) {
	cands := progressMetaCandidates(verifyView(630, 1000, 84<<20, 42*time.Second))
	require.GreaterOrEqual(t, len(cands), 5)
	assert.Contains(t, cands[0], "00:42")
	assert.NotContains(t, cands[1], "00:42")
	assert.Contains(t, cands[1], "MB/s")
	assert.NotContains(t, cands[2], "MB/s")
	assert.Contains(t, cands[2], "▰▰▰▰▰▰▱▱▱▱")
	assert.Contains(t, cands[3], "▰▰▰▰▱▱", "the bar shrinks to 6 cells")
	assert.Contains(t, cands[len(cands)-2], "63%", "the percent survives until the very end")
	assert.Equal(t, "", cands[len(cands)-1], "the poorest verify variant is no meta at all")
}

func TestProgressMetaCandidates_Indeterminate(t *testing.T) {
	cands := progressMetaCandidates(verifyView(0, 0, 0, 0))
	require.NotEmpty(t, cands)
	assert.NotContains(t, cands[0], "%", "no percent without a total")
	assert.Contains(t, cands[0], "▱")
}

func TestPickProgressMeta_DegradesUntilItFits(t *testing.T) {
	cands := progressMetaCandidates(verifyView(630, 1000, 84<<20, 42*time.Second))

	// wide: the richest variant fits beside an 8-rune name
	meta := pickProgressMeta(cands, 50)
	assert.Contains(t, meta, "00:42")

	// narrow: degrade to the bar-less percent, the name gives way
	meta = pickProgressMeta(cands, 14)
	assert.Equal(t, " 63%", meta)

	assert.Equal(t, "", pickProgressMeta(nil, 40))
}

// --- render ---

func stripANSI(s string) string { return ansiSeqRe.ReplaceAllString(s, "") }

func TestIndexListItemDelegate_ProgressRow(t *testing.T) {
	m := newTestModel()
	d := newIndexListItemDelegate(m)
	item := indexListItem{par2Filename: "a.par2", dir: "/d", desc: "2 h ago", status: index.StatusProcessing}
	lm := list.New([]list.Item{item}, d, 0, 0)
	lm.SetSize(60, 10)

	key := newTaskKey("/d", "a.par2")
	m.progress[key] = verifyView(630, 1000, 84<<20, 42*time.Second)

	var buf strings.Builder
	d.Render(&buf, lm, 0, item)
	out := stripANSI(buf.String())
	assert.Contains(t, out, "▰▰▰▰▰▰▱▱▱▱")
	assert.Contains(t, out, "63%")
	assert.Contains(t, out, "MB/s")
	assert.Contains(t, out, "00:42")
	assert.NotContains(t, out, "2 h ago", "the usual meta yields to the progress")

	// the task is finished: the usual meta is back
	delete(m.progress, key)
	buf.Reset()
	d.Render(&buf, lm, 0, item)
	assert.Contains(t, stripANSI(buf.String()), "2 h ago")
}

func TestIndexListItemDelegate_QueuedAndRepairRows(t *testing.T) {
	m := newTestModel()
	d := newIndexListItemDelegate(m)
	item := indexListItem{par2Filename: "a.par2", dir: "/d", status: index.StatusProcessing}
	lm := list.New([]list.Item{item}, d, 0, 0)
	lm.SetSize(60, 10)

	key := newTaskKey("/d", "a.par2")

	m.progress[key] = progressView{snap: progressSnapshot{phase: phaseQueued}}
	var buf strings.Builder
	d.Render(&buf, lm, 0, item)
	assert.Contains(t, stripANSI(buf.String()), "queued")

	m.progress[key] = progressView{snap: progressSnapshot{phase: phaseRepairWrite, writeFilesDone: 2, writeFilesTotal: 5}}
	buf.Reset()
	d.Render(&buf, lm, 0, item)
	out := stripANSI(buf.String())
	assert.Contains(t, out, "repair ▸ write 2/5 files")
	assert.NotContains(t, out, "▰")
}

func TestIndexListItemDelegate_ProgressRowNarrow(t *testing.T) {
	m := newTestModel()
	d := newIndexListItemDelegate(m)
	item := indexListItem{par2Filename: "movie-2024.par2", dir: "/d", status: index.StatusProcessing}
	lm := list.New([]list.Item{item}, d, 0, 0)
	lm.SetSize(24, 10) // avail = 19

	key := newTaskKey("/d", "movie-2024.par2")
	m.progress[key] = verifyView(630, 1000, 84<<20, 42*time.Second)

	var buf strings.Builder
	d.Render(&buf, lm, 0, item)
	out := stripANSI(buf.String())
	assert.Contains(t, out, "63%")
	assert.NotContains(t, out, "▰", "the bar must have degraded away")
	assert.LessOrEqual(t, len([]rune(out)), 19+5, "the row must fit the pane")
}

// --- sampling ---

func TestSampleProgress_SpeedAndETA(t *testing.T) {
	m := newTestModel()
	key := newTaskKey("/d", "a.par2")
	m.app.progress.add(key)

	t0 := time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)
	m.app.clock = func() time.Time { return t0 }
	m.app.progress.set(key, progressSnapshot{phase: phaseVerify, doneBytes: 0, totalBytes: 1000})
	m.sampleProgress()

	pv := m.progress[key]
	assert.Zero(t, pv.speed, "the first sample has no delta yet")
	assert.True(t, pv.lastTime.Equal(t0))

	// +1 s, +500 bytes → exactly 500 B/s, the EMA seeds with it
	t1 := t0.Add(time.Second)
	m.app.clock = func() time.Time { return t1 }
	m.app.progress.set(key, progressSnapshot{phase: phaseVerify, doneBytes: 500, totalBytes: 1000})
	m.sampleProgress()

	pv = m.progress[key]
	assert.Equal(t, float64(500), pv.speed)
	assert.Equal(t, time.Second, pv.eta)

	// +1 s, +500 bytes again → the EMA moves halfway to the new sample
	t2 := t1.Add(time.Second)
	m.app.clock = func() time.Time { return t2 }
	m.app.progress.set(key, progressSnapshot{phase: phaseVerify, doneBytes: 1000, totalBytes: 1000})
	m.sampleProgress()

	pv = m.progress[key]
	assert.Equal(t, 500.0, pv.speed, "the EMA is stable on a constant speed")
	assert.Zero(t, pv.eta, "nothing remains")

	// the task finished: the view is pruned
	m.app.progress.remove(key)
	m.sampleProgress()
	_, ok := m.progress[key]
	assert.False(t, ok)
}

func TestEtaOf(t *testing.T) {
	assert.Zero(t, etaOf(verifyView(100, 1000, 0, 0)), "no speed yet — no ETA")
	assert.Zero(t, etaOf(verifyView(1000, 1000, 100, 0)), "nothing remains")
	assert.Equal(t, 9*time.Second, etaOf(verifyView(100, 1000, 100, 0)))
}

// --- launch / finish wiring ---

// newVerifyModel builds a model with one verifiable index of a real
// (existing) directory and a program for the worker sends, following the
// TestModel_TaskCounters_Lifecycle pattern.
func newVerifyModel(t *testing.T) (*Model, string) {
	t.Helper()
	m := newTestModel()
	m.app.program = tea.NewProgram(m, tea.WithContext(m.app.ctx))
	m.focus = FocusIndex
	dir := t.TempDir() // must exist: verify checks the directory first
	m.setIndexList([]list.Item{
		indexListItem{par2Filename: "a.par2", dir: dir, status: index.StatusOK},
	}, "Index Files")
	m.indexList.SetSize(40, 10)
	return m, dir
}

func TestVerifySelected_DuplicateLaunchSilentlyIgnored(t *testing.T) {
	m, dir := newVerifyModel(t)

	m.verifySelected()
	assert.Equal(t, 1, m.verifying)
	snap, ok := m.app.progress.get(newTaskKey(dir, "a.par2"))
	require.True(t, ok)
	assert.Equal(t, phaseQueued, snap.phase)

	// wait for the first verify to actually run
	runner := m.app.par2.(*fakePar2)
	select {
	case <-runner.verifiedCh:
	case <-time.After(2 * time.Second):
		t.Fatal("Par2Runner.Verify was not called")
	}

	// the duplicate launch: silently ignored, the runner must not run again
	m.indexList.Select(0)
	m.verifySelected()
	assert.Equal(t, 1, m.verifying, "the duplicate launch must be a silent no-op")
	select {
	case <-runner.verifiedCh:
		t.Fatal("the duplicate launch must not verify again")
	case <-time.After(50 * time.Millisecond):
	}

	m.app.cancel()
	m.app.wg.Wait()
}

func TestVerifySelected_CollisionWithRunningCreate(t *testing.T) {
	m, dir := newVerifyModel(t)

	// a create of the same set is running under the same key
	m.app.progress.add(newTaskKey(dir, "a.par2"))

	m.verifySelected()
	assert.Equal(t, 0, m.verifying, "verifying a set being created must be a no-op")
}

func TestHandleVerifyFinished_ClearsProgress(t *testing.T) {
	m := newTestModel()
	key := newTaskKey("/d", "a.par2")
	m.app.progress.add(key)
	m.progress[key] = verifyView(1, 2, 1, time.Second)

	m.handleVerifyFinished(indexVerifyFinishedMsg{dir: "/d", par2Filename: "a.par2", status: index.StatusOK})

	_, ok := m.app.progress.get(key)
	assert.False(t, ok, "the tracker entry must be gone")
	_, ok = m.progress[key]
	assert.False(t, ok, "the smoothed view must be gone")
}

// --- synthesized rows for running tasks ---

func indexItemsOf(items []list.Item) []indexListItem {
	out := make([]indexListItem, 0, len(items))
	for _, it := range items {
		if idx, ok := it.(indexListItem); ok {
			out = append(out, idx)
		}
	}
	return out
}

func TestAppendRunningTasks_SynthesizesMissingCreates(t *testing.T) {
	m := newTestModel()
	m.app.progress.add(newTaskKey("/x", "a.par2"))
	m.app.progress.add(newTaskKey("/y", "b.par2"))

	// a database row already covers one of the two tasks: no duplicate
	items := m.appendRunningTasks([]list.Item{
		indexListItem{par2Filename: "a.par2", dir: "/x", status: index.StatusProcessing},
	}, "")
	got := indexItemsOf(items)
	require.Len(t, got, 2)
	assert.Equal(t, "a.par2", got[0].par2Filename)
	assert.Equal(t, "b.par2", got[1].par2Filename)
	assert.Equal(t, "/y", got[1].dir)
	assert.Equal(t, index.StatusProcessing, got[1].status)
}

func TestAppendRunningTasks_DirFilter(t *testing.T) {
	m := newTestModel()
	m.app.progress.add(newTaskKey("/x", "a.par2"))
	m.app.progress.add(newTaskKey("/y", "b.par2"))

	// the collapsed mode keeps only the tasks of the current directory
	items := m.appendRunningTasks(nil, "/x")
	got := indexItemsOf(items)
	require.Len(t, got, 1)
	assert.Equal(t, "a.par2", got[0].par2Filename)
	assert.Equal(t, "/x", got[0].dir)
}

func TestExpandIndexList_ShowsRunningCreates(t *testing.T) {
	m := newTestModel()
	dir := t.TempDir()
	other := t.TempDir()
	m.currentDir = dir
	m.app.progress.add(newTaskKey(dir, "first.par2"))
	m.app.progress.add(newTaskKey(other, "second.par2"))

	m.expandIndexList()

	got := indexItemsOf(m.indexList.Items())
	require.Len(t, got, 2, "both running creates must survive the expansion")
	assert.Equal(t, "first.par2", got[0].par2Filename)
	assert.Equal(t, "second.par2", got[1].par2Filename)
}

func TestCollapseIndexList_KeepsRunningCreateOfCurrentDir(t *testing.T) {
	m := newTestModel()
	dir := t.TempDir()
	other := t.TempDir()
	m.currentDir = dir
	m.indexListExpanded = true // as after an expansion
	m.app.progress.add(newTaskKey(dir, "first.par2"))
	m.app.progress.add(newTaskKey(other, "second.par2"))

	m.collapseIndexList()

	got := indexItemsOf(m.indexList.Items())
	require.Len(t, got, 1, "only the current directory's task comes back")
	assert.Equal(t, "first.par2", got[0].par2Filename)
	assert.False(t, m.indexListExpanded)
}

func TestBuildModelForDirectory_ShowsRunningCreateOnReturn(t *testing.T) {
	m := newTestModel()
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "movie.mkv"), []byte("x"), 0o644))

	// a create is running: its .par2 does not exist on disk yet
	m.app.progress.add(newTaskKey(dir, "movie.mkv.par2"))
	m.app.progress.add(newTaskKey(dir, "other.mkv.par2"))

	_, err := m.buildModelForDirectory(dir)
	require.NoError(t, err)

	got := indexItemsOf(m.indexList.Items())
	require.Len(t, got, 2, "both running creates must survive the navigation")
	assert.Equal(t, "movie.mkv.par2", got[0].par2Filename)
	assert.Equal(t, "other.mkv.par2", got[1].par2Filename)
}
