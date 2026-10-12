package tui

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"

	"github.com/AhmetcanOgz/multiagent/internal/cli"
	"github.com/AhmetcanOgz/multiagent/internal/limits"
	"github.com/AhmetcanOgz/multiagent/internal/orchestrator"
	"github.com/AhmetcanOgz/multiagent/internal/pool"
	"github.com/AhmetcanOgz/multiagent/internal/testutil"
)

func send(m tea.Model, msgs ...tea.Msg) tea.Model {
	for _, msg := range msgs {
		m, _ = m.Update(msg)
	}
	return m
}

func TestSubmitAndShowReport(t *testing.T) {
	bin := testutil.FakeBin(t)
	p := pool.New()
	p.Add(&pool.Lane{Provider: "codex", Account: "a", Adapter: cli.Codex{}, Binary: filepath.Join(bin, "codex")}, 2)
	o := orchestrator.New(p, nil, limits.NewBreaker(limits.BreakerConfig{}), nil, orchestrator.Options{}, nil)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var m tea.Model = newModel(ctx, o, "test")
	m = send(m, tea.WindowSizeMsg{Width: 120, Height: 30}, tickMsg{})

	view := ansi.Strip(m.View())
	for _, want := range []string{"AGENTS", "codex-a-1", "codex-a-2", "codex/a ok", "henüz görev yok"} {
		if !strings.Contains(view, want) {
			t.Fatalf("ekranda %q yok:\n%s", want, view)
		}
	}

	m = send(m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("testleri yaz")}, tea.KeyMsg{Type: tea.KeyEnter})
	deadline := time.Now().Add(10 * time.Second)
	for {
		m = send(m, tickMsg{})
		if strings.Contains(ansi.Strip(m.View()), "job-1 done") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("job bitmedi:\n%s", ansi.Strip(m.View()))
		}
		time.Sleep(20 * time.Millisecond)
	}

	m = send(m, tea.KeyMsg{Type: tea.KeyTab})
	view = ansi.Strip(m.View())
	if !strings.Contains(view, "done: testleri yaz") {
		t.Fatalf("rapor sekmesinde sonuç yok:\n%s", view)
	}
	for i, line := range strings.Split(view, "\n") {
		if w := ansi.StringWidth(line); w > 120 {
			t.Errorf("satır %d ekrandan taşıyor (%d): %q", i, w, line)
		}
	}
}
