package cli_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/AhmetcanOgz/multiagent/internal/cli"
	"github.com/AhmetcanOgz/multiagent/internal/testutil"
)

func req(t *testing.T, provider string, env ...string) cli.Request {
	return cli.Request{
		Prompt: "TASK:\nfix the bug",
		Binary: filepath.Join(testutil.FakeBin(t), provider),
		Env:    env,
	}
}

func TestRunAllProviders(t *testing.T) {
	for _, p := range []string{"claude", "codex", "antigravity"} {
		t.Run(p, func(t *testing.T) {
			a, _ := cli.ForProvider(p)
			var kinds []cli.EventKind
			res, err := cli.Run(context.Background(), a, req(t, p), func(ev cli.Event) { kinds = append(kinds, ev.Kind) })
			if err != nil {
				t.Fatal(err)
			}
			if res.Text != "done: fix the bug" || res.IsError || res.SessionID == "" || res.Usage.Total() == 0 {
				t.Errorf("sonuç = %+v", res)
			}
			if kinds[0] != cli.EventInit || kinds[len(kinds)-1] != cli.EventResult {
				t.Errorf("event sırası = %v", kinds)
			}
		})
	}
}

func TestRunRateLimitAndFailure(t *testing.T) {
	for _, p := range []string{"claude", "codex", "antigravity"} {
		a, _ := cli.ForProvider(p)
		res, err := cli.Run(context.Background(), a, req(t, p, "FAKE_MODE=ratelimit"), nil)
		if err != nil || !res.IsError || !res.RateLimited() {
			t.Errorf("%s ratelimit: err=%v res=%+v", p, err, res)
		}
		res, err = cli.Run(context.Background(), a, req(t, p, "FAKE_MODE=fail"), nil)
		if err != nil || !res.IsError || res.RateLimited() || res.ErrMsg != "boom" {
			t.Errorf("%s fail: err=%v res=%+v", p, err, res)
		}
	}
	// Claude limit bildiriminde sıfırlanma zamanını taşır.
	res, _ := cli.Run(context.Background(), cli.Claude{}, req(t, "claude", "FAKE_MODE=ratelimit"), nil)
	if res.RateLimit.ResetsAt.IsZero() {
		t.Error("resetsAt boş")
	}
}

func TestRunNoResult(t *testing.T) {
	res, err := cli.Run(context.Background(), cli.Codex{}, req(t, "codex", "FAKE_MODE=noresult"), nil)
	if err == nil || !res.IsError {
		t.Fatalf("hata bekleniyordu: %v %+v", err, res)
	}
}

func TestRunMissingBinary(t *testing.T) {
	r := cli.Request{Prompt: "x", Binary: "/yok/boyle/bir/cli"}
	if _, err := cli.Run(context.Background(), cli.Claude{}, r, nil); err == nil {
		t.Fatal("hata bekleniyordu")
	}
}

func TestRunCancelKillsProcess(t *testing.T) {
	log := filepath.Join(t.TempDir(), "log")
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, err := cli.Run(ctx, cli.Claude{}, req(t, "claude", "FAKE_MODE=hang", "FAKE_LOG="+log), nil)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v", err)
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Fatalf("iptal %s sürdü", d)
	}
	b, _ := os.ReadFile(log)
	if !strings.Contains(string(b), "hang") {
		t.Errorf("sahte CLI hiç çalışmamış: %q", b)
	}
}

func TestRunMissingBinaryIsNotStarted(t *testing.T) {
	a, _ := cli.ForProvider("claude")
	_, err := cli.Run(context.Background(), a, cli.Request{Prompt: "x", Binary: filepath.Join(t.TempDir(), "yok")}, nil)
	if !errors.Is(err, cli.ErrNotStarted) {
		t.Fatalf("err = %v", err)
	}
}

func TestRunReportsDeniedCommand(t *testing.T) {
	a, _ := cli.ForProvider("antigravity")
	res, err := cli.Run(context.Background(), a, req(t, "antigravity", "FAKE_MODE=denied"), nil)
	if err != nil || !res.IsError || res.Denied != "run_command: rm -rf build" || res.SessionID == "" {
		t.Fatalf("err=%v res=%+v", err, res)
	}
}
