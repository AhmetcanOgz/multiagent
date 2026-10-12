package limits

import (
	"errors"
	"testing"
	"time"

	"github.com/AhmetcanOgz/multiagent/internal/cli"
)

type clock struct{ t time.Time }

func (c *clock) now() time.Time      { return c.t }
func (c *clock) add(d time.Duration) { c.t = c.t.Add(d) }
func limited(reset time.Time) cli.Result {
	return cli.Result{IsError: true, RateLimit: &cli.RateLimitInfo{Limited: true, ResetsAt: reset}}
}

func newTest() (*Breaker, *clock) {
	c := &clock{t: time.Date(2026, 10, 12, 12, 0, 0, 0, time.UTC)}
	b := NewBreaker(BreakerConfig{Cooldown: time.Minute, MaxCooldown: 4 * time.Minute, FailureThreshold: 2, SoftUtilization: 0.9})
	b.SetClock(c.now)
	return b, c
}

func TestRateLimitUsesResetTime(t *testing.T) {
	b, c := newTest()
	b.Observe("claude/a", limited(c.t.Add(10*time.Minute)), nil)
	if b.Allow("claude/a") {
		t.Fatal("limitteki lane açık olmamalı")
	}
	c.add(9 * time.Minute)
	if b.Peek("claude/a") {
		t.Fatal("reset zamanından önce açıldı")
	}
	c.add(2 * time.Minute)
	if !b.Allow("claude/a") {
		t.Fatal("reset sonrası probe izni verilmeli")
	}
	if b.Allow("claude/a") || b.Peek("claude/a") {
		t.Fatal("probe sürerken ikinci iş verilmemeli")
	}
	if s := b.Snapshot()["claude/a"]; s.State != HalfOpen {
		t.Errorf("durum = %s", s.State)
	}
	b.Observe("claude/a", cli.Result{}, nil)
	if !b.Allow("claude/a") || !b.Allow("claude/a") {
		t.Fatal("başarılı probe sonrası lane kapanmalı (serbest)")
	}
}

func TestBackoffDoublesAndCaps(t *testing.T) {
	b, c := newTest()
	want := []time.Duration{time.Minute, 2 * time.Minute, 4 * time.Minute, 4 * time.Minute}
	for i, w := range want {
		b.Observe("codex/x", limited(time.Time{}), nil)
		until := b.Snapshot()["codex/x"].OpenUntil
		if got := until.Sub(c.t); got != w {
			t.Fatalf("adım %d: cooldown = %s, beklenen %s", i, got, w)
		}
		c.add(w)
		if !b.Allow("codex/x") {
			t.Fatalf("adım %d: cooldown sonrası probe yok", i)
		}
	}
}

func TestFailureThreshold(t *testing.T) {
	b, _ := newTest()
	b.Observe("antigravity/x", cli.Result{IsError: true}, nil)
	if !b.Peek("antigravity/x") {
		t.Fatal("tek hatada açılmamalı")
	}
	b.Observe("antigravity/x", cli.Result{}, errors.New("exit 1"))
	if b.Peek("antigravity/x") {
		t.Fatal("eşikte açılmalı")
	}
	if s := b.Snapshot()["antigravity/x"]; s.State != Open || s.Reason == "" {
		t.Errorf("snapshot = %+v", s)
	}
}

func TestAbortReleasesProbe(t *testing.T) {
	b, c := newTest()
	b.Observe("k", limited(time.Time{}), nil)
	c.add(time.Minute)
	if !b.Allow("k") {
		t.Fatal("probe yok")
	}
	b.Abort("k")
	if !b.Allow("k") {
		t.Fatal("abort sonrası probe geri verilmeli")
	}
}

func TestHotLane(t *testing.T) {
	b, _ := newTest()
	b.ObserveRateLimit("claude/a", &cli.RateLimitInfo{Utilization: 0.95})
	b.ObserveRateLimit("claude/b", &cli.RateLimitInfo{Utilization: 0.30})
	if !b.Hot("claude/a") || b.Hot("claude/b") {
		t.Error("soft limit yanlış")
	}
	if !b.Peek("claude/a") {
		t.Error("hot lane yine de kullanılabilir olmalı")
	}
}

func TestBudget(t *testing.T) {
	b := &Budget{MaxCostUSD: 1, MaxTokens: 1000}
	b.Add(0.5, 400)
	if err := b.Check(); err != nil {
		t.Fatal(err)
	}
	b.Add(0.6, 0)
	if err := b.Check(); err == nil {
		t.Fatal("maliyet aşımı yakalanmadı")
	}
	nb := &Budget{MaxTokens: 100}
	nb.Add(0, 100)
	if nb.Check() == nil {
		t.Fatal("token aşımı yakalanmadı")
	}
	if (&Budget{}).Check() != nil {
		t.Fatal("sınırsız bütçe hata vermemeli")
	}
}
