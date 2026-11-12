package pool

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/AhmetcanOgz/multiagent/internal/cli"
)

func lane(p, acc string) *Lane { return &Lane{Provider: p, Account: acc, Adapter: cli.Claude{}} }

func TestIDsAreUnique(t *testing.T) {
	p := New()
	l := lane("claude", "a")
	p.Add(l, 2)
	p.Add(l, 2)
	seen := map[string]bool{}
	for _, w := range p.Workers() {
		if seen[w.ID] {
			t.Fatalf("tekrarlanan id %s", w.ID)
		}
		seen[w.ID] = true
	}
	if len(seen) != 4 {
		t.Fatalf("worker sayısı %d", len(seen))
	}
}

// Aynı anda çok sayıda goroutine kiralasa da bir worker iki kez verilmemeli.
func TestConcurrentAcquireIsExclusive(t *testing.T) {
	p := New()
	p.Add(lane("claude", "a"), 3)
	p.Add(lane("codex", "b"), 2)

	var inUse sync.Map
	var maxBusy, busy atomic.Int32
	var wg sync.WaitGroup
	for i := 0; i < 50; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			w, err := p.Acquire(context.Background(), []string{"claude", "codex"}, nil, 10*time.Millisecond)
			if err != nil {
				t.Error(err)
				return
			}
			if _, loaded := inUse.LoadOrStore(w.ID, true); loaded {
				t.Errorf("%s iki kez kiralandı", w.ID)
			}
			n := busy.Add(1)
			for {
				m := maxBusy.Load()
				if n <= m || maxBusy.CompareAndSwap(m, n) {
					break
				}
			}
			time.Sleep(time.Millisecond)
			busy.Add(-1)
			inUse.Delete(w.ID)
			p.Release(w)
		}()
	}
	wg.Wait()
	if maxBusy.Load() > 5 {
		t.Fatalf("aynı anda %d worker, en fazla 5 olmalı", maxBusy.Load())
	}
}

func TestPriorityAndFilter(t *testing.T) {
	p := New()
	p.Add(lane("codex", "x"), 1)
	p.Add(lane("claude", "x"), 1)
	w := p.TryAcquire([]string{"claude", "codex"}, nil)
	if w == nil || w.Lane.Provider != "claude" {
		t.Fatalf("claude bekleniyordu: %+v", w)
	}
	if w2 := p.TryAcquire([]string{"claude"}, func(l *Lane) bool { return l.Provider != "codex" }); w2 != nil {
		t.Fatalf("filtre çalışmadı: %s", w2.ID)
	}
	// Listede olmayan provider'lar sona kalır ama yine de kullanılır.
	if w3 := p.TryAcquire([]string{"claude"}, nil); w3 == nil || w3.Lane.Provider != "codex" {
		t.Fatalf("fallback çalışmadı: %+v", w3)
	}
}

func TestSpreadsAcrossAccounts(t *testing.T) {
	p := New()
	p.Add(lane("claude", "a"), 2)
	p.Add(lane("claude", "b"), 2)
	w1 := p.TryAcquire([]string{"claude"}, nil)
	w2 := p.TryAcquire([]string{"claude"}, nil)
	if w1.Lane.Account == w2.Lane.Account {
		t.Fatalf("iş hesaplara yayılmadı: %s %s", w1.ID, w2.ID)
	}
}

func TestAcquireWaitsAndCancels(t *testing.T) {
	p := New()
	p.Add(lane("claude", "a"), 1)
	w := p.TryAcquire(nil, nil)

	got := make(chan *Worker)
	go func() {
		w2, _ := p.Acquire(context.Background(), nil, nil, time.Hour)
		got <- w2
	}()
	time.Sleep(20 * time.Millisecond)
	p.Release(w) // bekleyen Release ile uyanmalı, ticker'a kalmamalı
	select {
	case w2 := <-got:
		if w2 != w {
			t.Fatal("yanlış worker")
		}
	case <-time.After(time.Second):
		t.Fatal("Release bekleyeni uyandırmadı")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	if _, err := p.Acquire(ctx, nil, nil, time.Hour); err == nil {
		t.Fatal("iptal hatası bekleniyordu")
	}
}

func TestSetActivityShowsUntilRelease(t *testing.T) {
	p := New()
	p.Add(lane("claude", "a"), 1)
	w := p.TryAcquire(nil, nil)
	w.SetActivity("verify", "doğrulama: go test ./...")
	if i := w.Info(); i.ActivityKind != "verify" || i.Activity != "doğrulama: go test ./..." {
		t.Errorf("info = %+v", i)
	}
	p.Release(w)
	if i := w.Info(); i.ActivityKind != "" || i.Activity != "" {
		t.Errorf("release sonrası etkinlik kaldı: %+v", i)
	}
}
