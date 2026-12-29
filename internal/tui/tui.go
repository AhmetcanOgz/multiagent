// Package tui orchestrator'ı izlemek ve görev vermek için terminal arayüzü.
//
// Arayüz event'lere abone olmaz; her 300ms'de orchestrator'dan anlık görüntü (Snapshot)
// alır. Böylece kaçan event, yarış durumu veya bloklanan kanal riski olmaz.
package tui

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/charmbracelet/bubbles/textinput"
	"github.com/charmbracelet/bubbles/viewport"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"

	"github.com/AhmetcanOgz/multiagent/internal/limits"
	"github.com/AhmetcanOgz/multiagent/internal/orchestrator"
	"github.com/AhmetcanOgz/multiagent/internal/pool"
)

// Run TUI'yi başlatır; kullanıcı çıkana kadar bloklar. Çıkışta çalışan job'lar iptal edilir.
func Run(ctx context.Context, o *orchestrator.Orchestrator, title string) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	m := newModel(ctx, o, title)
	_, err := tea.NewProgram(m, tea.WithAltScreen(), tea.WithContext(ctx)).Run()
	if err == tea.ErrProgramKilled {
		err = nil
	}
	return err
}

type pane int

const (
	paneLog pane = iota
	paneReport
)

var (
	sTitle  = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("15")).Background(lipgloss.Color("62")).Padding(0, 1)
	sHeader = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("62"))
	sDim    = lipgloss.NewStyle().Foreground(lipgloss.Color("244"))
	sOK     = lipgloss.NewStyle().Foreground(lipgloss.Color("42"))
	sBusy   = lipgloss.NewStyle().Foreground(lipgloss.Color("214"))
	sBad    = lipgloss.NewStyle().Foreground(lipgloss.Color("203"))
	sSel    = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("15"))
	sTabOn  = lipgloss.NewStyle().Bold(true).Underline(true)
	sTabOff = lipgloss.NewStyle().Foreground(lipgloss.Color("244"))
	sBorder = lipgloss.NewStyle().BorderStyle(lipgloss.NormalBorder()).BorderTop(true).BorderForeground(lipgloss.Color("238"))
)

type tickMsg time.Time

type model struct {
	ctx   context.Context
	o     *orchestrator.Orchestrator
	title string

	snap     orchestrator.Snapshot
	selected int // seçili job indeksi
	pane     pane
	follow   bool // log en alttan takip edilsin mi

	input textinput.Model
	vp    viewport.Model
	top   string // layout() tarafından üretilen üst bölüm
	w, h  int
}

func newModel(ctx context.Context, o *orchestrator.Orchestrator, title string) model {
	in := textinput.New()
	in.Placeholder = "Type a task, press Enter to submit"
	in.Prompt = "› "
	in.CharLimit = 4000
	in.Focus()
	return model{ctx: ctx, o: o, title: title, input: in, vp: viewport.New(80, 10), follow: true, selected: -1}
}

func tick() tea.Cmd {
	return tea.Tick(300*time.Millisecond, func(t time.Time) tea.Msg { return tickMsg(t) })
}

func (m model) Init() tea.Cmd { return tea.Batch(textinput.Blink, tick()) }

func (m model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	var cmds []tea.Cmd
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.w, m.h = msg.Width, msg.Height
		m.input.Width = max(10, msg.Width-4)
	case tickMsg:
		m.snap = m.o.Snapshot()
		if m.selected >= len(m.snap.Jobs) || (m.selected < 0 && len(m.snap.Jobs) > 0) {
			m.selected = len(m.snap.Jobs) - 1
		}
		cmds = append(cmds, tick())
	case tea.KeyMsg:
		switch msg.String() {
		case "ctrl+c":
			return m, tea.Quit
		case "enter":
			if t := strings.TrimSpace(m.input.Value()); t != "" {
				m.o.Submit(m.ctx, t)
				m.input.Reset()
				m.snap = m.o.Snapshot()
				m.selected = len(m.snap.Jobs) - 1
				m.pane, m.follow = paneLog, true
			}
		case "tab":
			if m.pane == paneLog {
				m.pane = paneReport
				m.vp.GotoTop()
			} else {
				m.pane, m.follow = paneLog, true
			}
		case "ctrl+p":
			if m.selected > 0 {
				m.selected--
				m.vp.GotoTop()
			}
		case "ctrl+n":
			if m.selected < len(m.snap.Jobs)-1 {
				m.selected++
				m.vp.GotoTop()
			}
		case "ctrl+x":
			if j := m.job(); j != nil {
				m.o.Cancel(j.ID)
			}
		case "pgup", "pgdown", "up", "down":
			return m.scroll(msg)
		default:
			var c tea.Cmd
			m.input, c = m.input.Update(msg)
			cmds = append(cmds, c)
		}
	case tea.MouseMsg:
		return m.scroll(msg)
	}
	return m.layout(), tea.Batch(cmds...)
}

func (m model) scroll(msg tea.Msg) (tea.Model, tea.Cmd) {
	m = m.layout()
	var c tea.Cmd
	m.vp, c = m.vp.Update(msg)
	m.follow = m.vp.AtBottom()
	return m, c
}

func (m model) job() *orchestrator.JobInfo {
	if m.selected < 0 || m.selected >= len(m.snap.Jobs) {
		return nil
	}
	return &m.snap.Jobs[m.selected]
}

// layout üst bölümü üretir ve viewport'u kalan alana göre ayarlar.
// bubbletea'de View'deki değişiklikler kalıcı olmadığı için bu iş Update'te yapılır.
func (m model) layout() model {
	if m.w == 0 {
		return m
	}
	top := []string{m.header(), "", sHeader.Render("AGENTS")}
	top = append(top, m.agents()...)
	top = append(top, "", sHeader.Render("ACCOUNTS")+"  "+m.lanes())
	top = append(top, "", sHeader.Render("TASKS")+sDim.Render("  ctrl+n/p select · ctrl+x cancel"))
	top = append(top, m.jobs()...)
	m.top = m.clip(strings.Join(top, "\n"))

	used := lipgloss.Height(m.top) + 1 + 2 // sekmeler + çerçeveli input
	m.vp.Width = m.w
	m.vp.Height = max(3, m.h-used)
	m.vp.SetContent(m.bottomContent())
	if m.pane == paneLog && m.follow {
		m.vp.GotoBottom()
	}
	return m
}

func (m model) View() string {
	if m.w == 0 {
		return "loading…"
	}
	tabs := m.tab("Log", paneLog) + "  " + m.tab("Report", paneReport) + sDim.Render("   tab switch · ↑↓ pgup/pgdn scroll · ctrl+c quit")
	return lipgloss.JoinVertical(lipgloss.Left, m.top, m.clip(tabs), m.vp.View(), sBorder.Width(m.w).Render(m.input.View()))
}

func (m model) tab(name string, p pane) string {
	if m.pane == p {
		return sTabOn.Render(name)
	}
	return sTabOff.Render(name)
}

func (m model) header() string {
	budget := fmt.Sprintf("$%.2f", m.snap.SpentUSD)
	if m.snap.MaxUSD > 0 {
		budget += fmt.Sprintf(" / $%.2f", m.snap.MaxUSD)
	}
	tok := humanTokens(m.snap.Tokens)
	if m.snap.MaxTokens > 0 {
		tok += " / " + humanTokens(m.snap.MaxTokens)
	}
	busy := 0
	for _, w := range m.snap.Workers {
		if w.Status == pool.StatusBusy {
			busy++
		}
	}
	return sTitle.Render("multiagent") + " " + sDim.Render(m.title) + "   " +
		fmt.Sprintf("%d/%d busy · %s · %s tokens", busy, len(m.snap.Workers), budget, tok)
}

func (m model) agents() []string {
	ws := m.snap.Workers
	if m.snap.Planner != nil {
		ws = append([]pool.WorkerInfo{*m.snap.Planner}, ws...)
	}
	var lines []string
	for i, w := range ws {
		dot, status := sDim.Render("○"), sDim.Render("idle")
		if w.Status == pool.StatusBusy || (i == 0 && m.snap.Planner != nil && w.Task != "") {
			dot, status = sBusy.Render("●"), sBusy.Render("busy")
		}
		name := w.ID
		if i == 0 && m.snap.Planner != nil {
			name = "planner (" + w.Lane + ")"
		}
		model := w.Model
		if model == "" {
			model = "default"
		}
		detail := ""
		if w.Task != "" {
			detail = w.Task
			if w.Activity != "" {
				detail += "  " + sDim.Render(w.Activity)
			}
		} else if w.Activity != "" {
			detail = sDim.Render(w.Activity)
		} else if w.LastErr != "" {
			detail = sBad.Render("last error: " + oneLine(w.LastErr))
		}
		stats := sDim.Render(fmt.Sprintf("%3d jobs %7s tok $%.2f", w.Stats.Tasks, humanTokens(w.Stats.Usage.Total()), w.Stats.CostUSD))
		lines = append(lines, fmt.Sprintf(" %s %-28s %-12s %s %s  %s", dot, ansi.Truncate(name, 28, "…"), ansi.Truncate(model, 12, "…"), status, stats, detail))
	}
	return lines
}

func (m model) lanes() string {
	var parts []string
	for _, l := range m.snap.Lanes {
		var s string
		switch l.State {
		case limits.Open:
			s = sBad.Render(fmt.Sprintf("%s waiting→%s (%s)", l.Key, l.OpenUntil.Format("15:04"), l.Reason))
		case limits.HalfOpen:
			s = sBusy.Render(l.Key + " probing")
		default:
			s = sOK.Render(l.Key + " ok")
		}
		if l.Utilization > 0 {
			s += sDim.Render(fmt.Sprintf(" %d%%", int(l.Utilization*100)))
		}
		parts = append(parts, s)
	}
	return strings.Join(parts, "   ")
}

func (m model) jobs() []string {
	if len(m.snap.Jobs) == 0 {
		return []string{sDim.Render(" no tasks yet")}
	}
	// Son 4 job'ı ve seçili olanın alt görevlerini göster.
	start := max(0, len(m.snap.Jobs)-4)
	if m.selected >= 0 && m.selected < start {
		start = m.selected
	}
	var lines []string
	for i := start; i < len(m.snap.Jobs) && i < start+4; i++ {
		j := m.snap.Jobs[i]
		mark, style := " ", lipgloss.NewStyle()
		if i == m.selected {
			mark, style = "▸", sSel
		}
		lines = append(lines, fmt.Sprintf("%s %s %s %s", mark, style.Render(j.ID), stateStyle(j.State), oneLine(j.Task)))
		if i != m.selected {
			continue
		}
		for _, st := range j.Subtasks {
			who := st.WorkerID
			if who == "" && st.Provider != "" {
				who = "→" + st.Provider
			}
			deps := ""
			if len(st.DependsOn) > 0 {
				deps = sDim.Render(" ← " + strings.Join(st.DependsOn, ","))
			}
			extra := ""
			if st.Err != "" && st.State != orchestrator.Done {
				extra = "  " + sBad.Render(oneLine(st.Err))
			}
			lines = append(lines, fmt.Sprintf("     %-6s %s %-22s %s%s%s", st.ID, stateStyle(st.State), ansi.Truncate(who, 22, "…"), oneLine(st.Title), deps, extra))
		}
	}
	return lines
}

func (m model) bottomContent() string {
	if m.pane == paneReport {
		j := m.job()
		switch {
		case j == nil:
			return sDim.Render("No task selected.")
		case j.Report != "":
			out := j.Report
			if j.Err != "" {
				out = sBad.Render(j.Err) + "\n\n" + out
			}
			return wrap(out, m.w)
		case j.Err != "":
			return sBad.Render(j.Err)
		default:
			return sDim.Render("The report will appear here when the task finishes.")
		}
	}
	var b strings.Builder
	for _, e := range m.o.Log.Tail(300) {
		fmt.Fprintf(&b, "%s %s\n", sDim.Render(e.Time.Format("15:04:05")), e.Text)
	}
	return wrap(strings.TrimRight(b.String(), "\n"), m.w)
}

func (m model) clip(s string) string {
	lines := strings.Split(s, "\n")
	for i, l := range lines {
		lines[i] = ansi.Truncate(l, m.w, "…")
	}
	return strings.Join(lines, "\n")
}

func stateStyle(s orchestrator.State) string {
	label := fmt.Sprintf("%-9s", s)
	switch s {
	case orchestrator.Done:
		return sOK.Render(label)
	case orchestrator.Failed, orchestrator.Cancelled, orchestrator.Skipped:
		return sBad.Render(label)
	case orchestrator.Running, orchestrator.Planning, orchestrator.Synthesizing, orchestrator.Waiting:
		return sBusy.Render(label)
	}
	return sDim.Render(label)
}

func oneLine(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	return ansi.Truncate(s, 80, "…")
}

func wrap(s string, w int) string {
	if w <= 0 {
		return s
	}
	return ansi.Wrap(s, w, "")
}

func humanTokens(n int) string {
	switch {
	case n >= 1_000_000:
		return fmt.Sprintf("%.1fM", float64(n)/1e6)
	case n >= 1_000:
		return fmt.Sprintf("%.1fk", float64(n)/1e3)
	}
	return fmt.Sprint(n)
}
