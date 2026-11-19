package terminal

import (
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"server-locker/internal/app"
)

func newTestModel() Model {
	return New(make(chan app.Event), func() {}, true, 30*time.Minute)
}

func update(t *testing.T, m Model, msg tea.Msg) Model {
	t.Helper()
	next, _ := m.Update(msg)
	got, ok := next.(Model)
	if !ok {
		t.Fatalf("unexpected model type %T", next)
	}
	return got
}

func TestViewSuccessHasThreeLines(t *testing.T) {
	m := newTestModel()
	m = update(t, m, tea.WindowSizeMsg{Width: 80, Height: 24})
	m = update(t, m, app.Event{
		Kind: app.EventState,
		State: app.Snapshot{
			Status:      app.StatusOK,
			At:          time.Date(2026, 11, 12, 18, 2, 13, 0, time.Local),
			IP:          "1.2.3.4",
			NextRefresh: time.Now().Add(18*time.Minute + 24*time.Second),
		},
	})

	view := m.View()
	lines := strings.Split(view, "\n")
	if len(lines) != 3 {
		t.Fatalf("got %d lines: %q", len(lines), view)
	}
	if !strings.Contains(lines[0], "解锁成功") || !strings.Contains(lines[0], "下次刷新") {
		t.Fatalf("status line = %q", lines[0])
	}
	if !strings.Contains(lines[1], "#") || !strings.Contains(lines[1], "18:2") {
		t.Fatalf("progress line = %q", lines[1])
	}
	if !strings.Contains(lines[2], "r 刷新") || !strings.Contains(lines[2], "q 退出") {
		t.Fatalf("help line = %q", lines[2])
	}
}

func TestViewError(t *testing.T) {
	m := newTestModel()
	m = update(t, m, tea.WindowSizeMsg{Width: 80, Height: 24})
	m = update(t, m, app.Event{
		Kind: app.EventState,
		State: app.Snapshot{
			Status:  app.StatusError,
			At:      time.Now(),
			Err:     "网络超时",
			RetryAt: time.Now().Add(30 * time.Second),
		},
	})
	view := m.View()
	if !strings.Contains(view, "解锁失败") || !strings.Contains(view, "网络超时") {
		t.Fatalf("view = %q", view)
	}
	if len(strings.Split(view, "\n")) != 3 {
		t.Fatalf("view = %q", view)
	}
}

func TestProgressBarClamps(t *testing.T) {
	if got := progressBar(0, time.Minute, 10); got != "[----------]" {
		t.Fatalf("zero = %q", got)
	}
	if got := progressBar(time.Minute, time.Minute, 10); got != "[##########]" {
		t.Fatalf("full = %q", got)
	}
}

func TestShortDuration(t *testing.T) {
	if got := shortDuration(18 * time.Second); got != "18s" {
		t.Fatalf("18s = %q", got)
	}
	if got := shortDuration(90 * time.Second); got != "1m30s" {
		t.Fatalf("90s = %q", got)
	}
}
