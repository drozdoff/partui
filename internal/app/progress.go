package app

import (
	"fmt"
	"math"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/charmbracelet/bubbles/list"

	"partui/internal/index"
)

// The progress pipeline of a running task (plans/progress_ui.md §2):
//
//	worker goroutine → delegate → progressTracker (raw snapshots)
//	UI thread → spinner tick → Model.sampleProgress (EMA, ETA) → row render
//
// The callbacks fire per slice — thousands per second — so they never send
// tea.Msg; the spinner tick chain (~10 Hz, alive only while tasks run) is
// the only render cadence.

// taskKey identifies a running PAR2 task: the same pair the finish
// messages carry.
type taskKey struct {
	dir  string
	name string
}

func newTaskKey(dir, par2Filename string) taskKey {
	return taskKey{dir: dir, name: par2Filename}
}

// progressPhase is the stage of the running task; it renders as the label
// of the row's progress meta (plans/progress_ui.md §1).
type progressPhase byte

const (
	phaseQueued progressPhase = iota // waiting for a worker slot
	phaseVerify                      // verify scan, byte progress
	phaseCreate                      // create pass B (slices), byte progress
	phaseCreateVolumes               // create pass C (volumes), no callbacks
	phaseRepairScan                  // repair phase 1, byte progress
	phaseRepairWrite                 // repair phase 2, progress in files
)

// progressSnapshot is one sample of a task's progress, written by the
// worker goroutine via the delegate and read by the UI thread.
type progressSnapshot struct {
	phase           progressPhase
	doneBytes       int64
	totalBytes      int64
	writeFilesDone  int
	writeFilesTotal int
}

// progressTracker holds the live progress of all launched tasks. add
// happens on the UI thread before launch; the delegates set snapshots from
// worker goroutines; remove happens in the finish handlers.
type progressTracker struct {
	mu    sync.Mutex
	tasks map[taskKey]*atomic.Pointer[progressSnapshot]
}

func newProgressTracker() *progressTracker {
	return &progressTracker{tasks: make(map[taskKey]*atomic.Pointer[progressSnapshot])}
}

// add registers a task; false means a task with the same key is already
// active and the launch must be silently ignored — no error, no log: the
// progress row already shows it running (plans/progress_ui.md §2).
func (t *progressTracker) add(key taskKey) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	if _, ok := t.tasks[key]; ok {
		return false
	}
	p := &atomic.Pointer[progressSnapshot]{}
	p.Store(&progressSnapshot{phase: phaseQueued})
	t.tasks[key] = p
	return true
}

// remove drops the task; late delegate writes are discarded by set.
func (t *progressTracker) remove(key taskKey) {
	t.mu.Lock()
	defer t.mu.Unlock()
	delete(t.tasks, key)
}

// set stores a snapshot; a no-op when the task is already gone.
func (t *progressTracker) set(key taskKey, snap progressSnapshot) {
	t.mu.Lock()
	p, ok := t.tasks[key]
	t.mu.Unlock()
	if ok {
		p.Store(&snap)
	}
}

// get copies the latest snapshot of the task.
func (t *progressTracker) get(key taskKey) (progressSnapshot, bool) {
	t.mu.Lock()
	p, ok := t.tasks[key]
	t.mu.Unlock()
	if !ok {
		return progressSnapshot{}, false
	}
	return *p.Load(), true
}

// keys lists the active tasks in a stable order for the sampling pass.
func (t *progressTracker) keys() []taskKey {
	t.mu.Lock()
	defer t.mu.Unlock()
	ks := make([]taskKey, 0, len(t.tasks))
	for k := range t.tasks {
		ks = append(ks, k)
	}
	sort.Slice(ks, func(i, j int) bool {
		if ks[i].dir != ks[j].dir {
			return ks[i].dir < ks[j].dir
		}
		return ks[i].name < ks[j].name
	})
	return ks
}

// The Model-side smoothing: the raw snapshots arrive bursty, so the speed
// is an EMA over the sampled deltas and the ETA derives from it
// (plans/progress_ui.md §2).
type progressView struct {
	snap  progressSnapshot
	speed float64       // EMA of bytes per second; 0 = not measured yet
	eta   time.Duration // truncated to seconds; 0 = unknown

	// sampling state
	lastDone int64
	lastTime time.Time
}

const (
	// emaAlpha weighs the newest sample at every tick
	emaAlpha = 0.25
	// minSampleInterval is the smallest delta the speed EMA accepts
	minSampleInterval = 100 * time.Millisecond
)

// sampleProgress refreshes the Model-side progress views from the tracker.
// It runs on every spinner tick, while the tick chain is alive — that is,
// exactly while tasks are running (plans/progress_ui.md §2).
func (m *Model) sampleProgress() {
	if m.progress == nil {
		m.progress = make(map[taskKey]progressView)
	}
	now := m.app.now()
	for key := range m.progress {
		if _, ok := m.app.progress.get(key); !ok {
			delete(m.progress, key)
		}
	}
	for _, key := range m.app.progress.keys() {
		snap, ok := m.app.progress.get(key)
		if !ok {
			continue
		}
		pv := m.progress[key]
		if pv.lastTime.IsZero() {
			pv = progressView{snap: snap, lastDone: snap.doneBytes, lastTime: now}
		} else {
			if dt := now.Sub(pv.lastTime); dt >= minSampleInterval {
				if inst := float64(snap.doneBytes-pv.lastDone) / dt.Seconds(); inst >= 0 {
					if pv.speed <= 0 {
						pv.speed = inst
					} else {
						pv.speed = emaAlpha*inst + (1-emaAlpha)*pv.speed
					}
				}
				pv.lastDone = snap.doneBytes
				pv.lastTime = now
			}
			pv.snap = snap
		}
		pv.eta = etaOf(pv)
		m.progress[key] = pv
	}
}

// etaOf derives the ETA from the smoothed speed; 0 means unknown.
func etaOf(pv progressView) time.Duration {
	remaining := pv.snap.totalBytes - pv.snap.doneBytes
	if pv.speed <= 0 || remaining <= 0 {
		return 0
	}
	return time.Duration(float64(remaining) / pv.speed * float64(time.Second)).Truncate(time.Second)
}

// clearProgress drops the task's tracker entry and its smoothed view; the
// row falls back to the usual meta on the next render
// (plans/progress_ui.md §2). Called by the finish handlers.
func (m *Model) clearProgress(dir, par2Filename string) {
	key := newTaskKey(dir, par2Filename)
	m.app.progress.remove(key)
	delete(m.progress, key)
}

// progressViewFor returns the smoothed progress view of the item's task,
// when one is active (plans/progress_ui.md §4).
func (m *Model) progressViewFor(it indexListItem) (progressView, bool) {
	pv, ok := m.progress[newTaskKey(it.dir, it.par2Filename)]
	return pv, ok
}

// appendRunningTasks appends placeholder rows for the active tasks the
// freshly built list does not already contain. A create gets its database
// record only on success and the placeholder of addIndex lives only in the
// live list, so without this every rebuild — the expanded mode, a collapse,
// returning to the directory — would drop the running task from the screen
// together with its progress row. A non-empty dir keeps only the tasks of
// that directory (the collapsed mode); the empty dir means all of them
// (the expanded mode).
func (m *Model) appendRunningTasks(items []list.Item, dir string) []list.Item {
	present := make(map[taskKey]struct{}, len(items))
	for _, it := range items {
		if idx, ok := it.(indexListItem); ok {
			present[newTaskKey(idx.dir, idx.par2Filename)] = struct{}{}
		}
	}

	appended := items
	for _, key := range m.app.progress.keys() {
		if dir != "" && key.dir != dir {
			continue
		}
		if _, ok := present[key]; ok {
			continue
		}
		item := indexListItem{
			par2Filename: key.name,
			dir:          key.dir,
			status:       index.StatusProcessing,
		}
		item.desc = formatIndexMeta(item, m.indexListExpanded, m.app.now())
		appended = append(appended, item)
		present[key] = struct{}{}
	}
	return appended
}

// minProgressName is how many runes the name keeps while richer progress
// variants still fit (plans/progress_ui.md §1).
const minProgressName = 8

// phaseLabel renders the phase prefix of the progress meta. The single
// phases verify and create carry no label — the ● marker in the work color
// already says the row is busy (plans/progress_ui.md §1).
func phaseLabel(p progressPhase) string {
	switch p {
	case phaseQueued:
		return "queued"
	case phaseCreateVolumes:
		return "create ▸ volumes"
	case phaseRepairScan:
		return "repair ▸ scan"
	case phaseRepairWrite:
		return "repair ▸ write"
	default:
		return ""
	}
}

// progressMetaCandidates builds the meta variants of a progress row from
// the richest to the poorest; the render picks the first that fits
// (plans/progress_ui.md §1).
func progressMetaCandidates(pv progressView) []string {
	label := phaseLabel(pv.snap.phase)
	join := func(segs ...string) string {
		out := make([]string, 0, len(segs))
		for _, s := range segs {
			if s != "" {
				out = append(out, s)
			}
		}
		return strings.Join(out, " ")
	}

	switch pv.snap.phase {
	case phaseQueued, phaseCreateVolumes:
		// no callbacks in these phases: the label is all there is
		return []string{join(label)}
	case phaseRepairWrite:
		files := fmt.Sprintf("%d/%d files", pv.snap.writeFilesDone, pv.snap.writeFilesTotal)
		return []string{join(label, files), files}
	default:
		if pv.snap.totalBytes <= 0 {
			// indeterminate: a bar without a percent (plans/progress_ui.md §6)
			return []string{join(label, renderBar(0, 10)), join(label)}
		}
		ratio := float64(pv.snap.doneBytes) / float64(pv.snap.totalBytes)
		bar10, bar6 := renderBar(ratio, 10), renderBar(ratio, 6)
		pct := fmt.Sprintf("%3d%%", int(ratio*100))
		speed, eta := formatSpeed(pv.speed), formatETA(pv.eta)
		return []string{
			join(label, bar10, pct, speed, eta),
			join(label, bar10, pct, speed),
			join(label, bar10, pct),
			join(label, bar6, pct),
			join(label, pct),
			join(label),
		}
	}
}

// pickProgressMeta returns the richest candidate that fits avail columns
// next to the name and its two separating columns while the name keeps at
// least minProgressName runes; when none does, the poorest variant wins and
// the name gives way (plans/progress_ui.md §1).
func pickProgressMeta(cands []string, avail int) string {
	if len(cands) == 0 {
		return ""
	}
	for _, c := range cands {
		if avail-utf8.RuneCountInString(c)-2 >= minProgressName {
			return c
		}
	}
	return cands[len(cands)-1]
}

// renderBar renders the ▰▱ bar of w cells for the ratio, clamped to [0,1].
func renderBar(ratio float64, w int) string {
	if ratio < 0 {
		ratio = 0
	}
	if ratio > 1 {
		ratio = 1
	}
	filled := int(math.Round(ratio * float64(w)))
	return strings.Repeat("▰", filled) + strings.Repeat("▱", w-filled)
}

// formatSpeed renders bytes per second the way formatFileSize renders
// sizes; empty below 1 KB/s — such a speed says nothing and is hidden
// (plans/progress_ui.md §8).
func formatSpeed(bps float64) string {
	if bps < 1024 {
		return ""
	}
	return formatFileSize(uint64(bps)) + "/s"
}

// formatETA renders the remaining time as mm:ss or h:mm:ss; empty when
// unknown (plans/progress_ui.md §2).
func formatETA(d time.Duration) string {
	if d <= 0 {
		return ""
	}
	total := int(d.Seconds())
	if h := total / 3600; h > 0 {
		return fmt.Sprintf("%d:%02d:%02d", h, (total%3600)/60, total%60)
	}
	return fmt.Sprintf("%02d:%02d", total/60, total%60)
}
