package terminal

import (
	"context"
	"fmt"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/mattn/go-runewidth"

	"server-locker/internal/app"
)

type tickMsg time.Time

type channelClosedMsg struct{}

type Model struct {
	events  <-chan app.Event
	refresh func()
	state   app.Snapshot
	width   int
	noColor bool
	total   time.Duration
	errs    []string
	showErr bool
}

const maxErrors = 50

func New(events <-chan app.Event, refresh func(), noColor bool, total time.Duration) Model {
	if total <= 0 {
		total = 30 * time.Minute
	}
	return Model{
		events:  events,
		refresh: refresh,
		state:   app.Snapshot{Status: app.StatusStarting, At: time.Now()},
		width:   80,
		noColor: noColor,
		total:   total,
	}
}

func (m Model) Init() tea.Cmd {
	return tea.Batch(m.waitEvent(), tick())
}

func (m Model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width = msg.Width
		return m, nil

	case tea.KeyMsg:
		switch msg.String() {
		case "r":
			if m.refresh != nil {
				m.refresh()
			}
			return m, nil
		case "e":
			m.showErr = !m.showErr
			return m, nil
		case "esc":
			m.showErr = false
			return m, nil
		case "q", "ctrl+c":
			return m, tea.Quit
		}
		return m, nil

	case tickMsg:
		return m, tick()

	case channelClosedMsg:
		return m, tea.Quit

	case app.Event:
		switch msg.Kind {
		case app.EventState:
			m.state = msg.State
			if msg.State.Status == app.StatusError && msg.State.Err != "" {
				m.errs = appendError(m.errs, "解锁失败："+msg.State.Err)
			}
			return m, m.waitEvent()
		case app.EventLog:
			text := strings.Join(strings.Fields(msg.Text), " ")
			m.errs = appendError(m.errs, text)
			return m, m.waitEvent()
		}
		return m, m.waitEvent()
	}
	return m, nil
}

func (m Model) View() string {
	width := m.width
	if width < 30 {
		width = 30
	}
	if width > 120 {
		width = 120
	}

	lines := []string{m.statusLine(width), m.progressLine(width)}
	if m.showErr {
		lines = append(lines, m.errorPanel(width)...)
	}
	lines = append(lines, m.helpLine())

	return strings.Join(lines, "\n")
}

func (m Model) helpLine() string {
	if m.showErr {
		return "e 关闭错误   r 刷新   q 退出"
	}
	return "r 刷新   e 错误详情   q 退出"
}

func (m Model) statusLine(width int) string {
	at := m.state.At
	if at.IsZero() {
		at = time.Now()
	}
	stamp := at.Format("15:04:05")
	var text string
	style := lipgloss.NewStyle()
	switch m.state.Status {
	case app.StatusOK:
		text = fmt.Sprintf("[%s] 解锁成功 | 下次刷新 %s", stamp, m.state.NextRefresh.Format("15:04:05"))
		style = style.Foreground(lipgloss.Color("2"))
	case app.StatusSyncing:
		text = fmt.Sprintf("[%s] 正在解锁...", stamp)
		style = style.Foreground(lipgloss.Color("3"))
	case app.StatusError:
		text = fmt.Sprintf("[%s] 解锁失败，按 e 查看错误", stamp)
		style = style.Foreground(lipgloss.Color("1"))
	default:
		text = fmt.Sprintf("[%s] 正在启动...", stamp)
	}
	text = runewidth.Truncate(text, width-1, "…")
	if m.noColor {
		return text
	}
	return style.Render(text)
}

// errorPanel renders the buffered error messages instead of printing them
// above the interface, so repeated timeouts do not flood the terminal.
func (m Model) errorPanel(width int) []string {
	out := []string{"最近错误（e 关闭）:"}
	if len(m.errs) == 0 {
		return append(out, "  暂无错误记录")
	}
	start := 0
	if len(m.errs) > 8 {
		start = len(m.errs) - 8
	}
	style := lipgloss.NewStyle().Foreground(lipgloss.Color("1"))
	for _, text := range m.errs[start:] {
		line := runewidth.Truncate("  "+text, width-1, "…")
		if !m.noColor {
			line = style.Render(line)
		}
		out = append(out, line)
	}
	return out
}

func appendError(errs []string, text string) []string {
	if text == "" || (len(errs) > 0 && errs[len(errs)-1] == text) {
		return errs
	}
	errs = append(errs, text)
	if len(errs) > maxErrors {
		errs = errs[len(errs)-maxErrors:]
	}
	return errs
}

func (m Model) progressLine(width int) string {
	if m.state.Status != app.StatusOK || m.state.NextRefresh.IsZero() {
		if m.state.Status == app.StatusError && !m.state.RetryAt.IsZero() {
			return shortDuration(time.Until(m.state.RetryAt)) + " 后重试"
		}
		return "..."
	}
	barWidth := 40
	if width < 70 {
		barWidth = 20
	}
	remaining := time.Until(m.state.NextRefresh)
	if remaining < 0 {
		remaining = 0
	}
	bar := progressBar(remaining, m.total, barWidth)
	text := fmt.Sprintf("%s  %s", formatMMSS(remaining), bar)
	return runewidth.Truncate(text, width-1, "…")
}

func (m Model) waitEvent() tea.Cmd {
	return func() tea.Msg {
		ev, ok := <-m.events
		if !ok {
			return channelClosedMsg{}
		}
		return ev
	}
}

func tick() tea.Cmd {
	return tea.Tick(time.Second, func(t time.Time) tea.Msg {
		return tickMsg(t)
	})
}

func progressBar(remaining, total time.Duration, width int) string {
	if width < 4 {
		width = 4
	}
	if total <= 0 {
		total = 30 * time.Minute
	}
	ratio := float64(remaining) / float64(total)
	if ratio < 0 {
		ratio = 0
	}
	if ratio > 1 {
		ratio = 1
	}
	filled := int(ratio * float64(width))
	if filled > width {
		filled = width
	}
	return "[" + strings.Repeat("#", filled) + strings.Repeat("-", width-filled) + "]"
}

func formatMMSS(d time.Duration) string {
	if d < 0 {
		d = 0
	}
	total := int(d.Round(time.Second) / time.Second)
	return fmt.Sprintf("%02d:%02d", total/60, total%60)
}

func shortDuration(d time.Duration) string {
	if d < 0 {
		d = 0
	}
	total := int(d.Round(time.Second) / time.Second)
	if total < 60 {
		return fmt.Sprintf("%ds", total)
	}
	return fmt.Sprintf("%dm%02ds", total/60, total%60)
}

// Run starts the Bubble Tea inline program and stops it when ctx is canceled.
func Run(ctx context.Context, events <-chan app.Event, refresh func(), noColor bool, total time.Duration) error {
	p := tea.NewProgram(New(events, refresh, noColor, total))
	go func() {
		<-ctx.Done()
		p.Quit()
	}()
	_, err := p.Run()
	return err
}
