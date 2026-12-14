package app

// Dependencies used by the Update handlers live on the model's App (m.app):
// - m.app.wg: sync.WaitGroup - tracks background goroutines
// - m.app.store: IndexStore - index persistence
// - m.app.logger: *slog.Logger - structured logging
// - m.app.program: *tea.Program - receives messages from worker goroutines
//
// Update only dispatches: key handling lives in keys.go, the handlers for
// goroutine completion messages in handlers_create.go / handlers_verify.go.

import (
	"github.com/charmbracelet/bubbles/spinner"
	tea "github.com/charmbracelet/bubbletea"
)

func (m *Model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		return m, m.handleWindowSize(msg)
	case tea.KeyMsg:
		return m.handleKeyMsg(msg)
	case parCreateFinishedMsg:
		return m, m.handleParCreateFinished(msg)
	case parCreateErrorMsg:
		return m, m.handleParCreateError(msg)
	case indexVerifyFinishedMsg:
		return m, m.handleVerifyFinished(msg)
	case indexRepairFinishedMsg:
		return m, m.handleRepairFinished(msg)
	case archivedLoadedMsg:
		return m, m.handleArchivedLoaded(msg)
	case clearErrorMsg:
		return m, m.handleClearErrorMsg()
	case spinner.TickMsg:
		var cmds []tea.Cmd
		var cmd tea.Cmd
		m.fileList, cmd = m.fileList.Update(msg)
		cmds = append(cmds, cmd)
		// the footer spinner keeps ticking only while tasks are running —
		// dropping the next tick ends the chain (see Model.spinCmd)
		m.spinner, cmd = m.spinner.Update(msg)
		if m.jobsActive() {
			// the tick is also the render cadence of the progress rows:
			// fresh snapshots, smoothed speed and ETA (plans/progress_ui.md §2)
			m.sampleProgress()
			cmds = append(cmds, cmd)
		} else {
			m.spinning = false
		}
		return m, tea.Batch(cmds...)
	}

	return m, nil
}
