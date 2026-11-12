// Package pool agent slot'larını (worker) ve onların hesap hatlarını (lane) yönetir.
//
// Bir worker uzun yaşayan bir process değildir: her görevde CLI'ı headless çalıştırır
// ve isterse önceki oturumu resume eder. Bu sayede çökme, takılma, TTY sorunları olmaz.
package pool

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/AhmetcanOgz/multiagent/internal/cli"
)

// Lane bir provider + hesap çiftidir. Rate limitler hesap başına işler,
// o yüzden circuit breaker anahtarı da lane'dir.
type Lane struct {
	Provider  string
	Account   string
	Adapter   cli.Adapter
	Binary    string
	Model     string
	ExtraArgs []string
	Env       []string
	// AllowedCommands doluysa bu lane'deki agent yalnızca bu öneklerle başlayan kabuk komutlarını çalıştırabilir.
	AllowedCommands []string
}

// Key breaker ve log'larda kullanılan benzersiz isim, örn "claude/personal".
func (l *Lane) Key() string { return l.Provider + "/" + l.Account }

type Status string

const (
	StatusIdle Status = "idle"
	StatusBusy Status = "busy"
)

// Stats worker'ın birikmiş istatistikleri.
type Stats struct {
	Tasks    int
	Failures int
	Usage    cli.Usage
	CostUSD  float64
}

// Worker tek bir agent slot'u.
type Worker struct {
	ID   string
	Lane *Lane

	mu        sync.Mutex
	status    Status
	sessionID string
	task      string
	activity  string
	actKind   string
	lastErr   string
	stats     Stats
}

// NewWorker pool dışında kullanılacak bir worker oluşturur (ör. planlayıcı).
func NewWorker(id string, lane *Lane) *Worker {
	return &Worker{ID: id, Lane: lane, status: StatusIdle}
}

// WorkerInfo worker'ın anlık kopyası (TUI ve log için).
type WorkerInfo struct {
	ID       string
	Lane     string
	Provider string
	Model    string
	Status   Status
	Task     string
	Activity string
	// ActivityKind etkinliğin türü: start | text | tool | verify | wait ("" = yok).
	ActivityKind string
	LastErr      string
	SessionID    string
	Stats        Stats
}

func (w *Worker) Info() WorkerInfo {
	w.mu.Lock()
	defer w.mu.Unlock()
	return WorkerInfo{
		ID: w.ID, Lane: w.Lane.Key(), Provider: w.Lane.Provider, Model: w.Lane.Model,
		Status: w.status, Task: w.task, Activity: w.activity, ActivityKind: w.actKind, LastErr: w.lastErr,
		SessionID: w.sessionID, Stats: w.stats,
	}
}

// RunOptions tek bir çalıştırmanın ayarları.
type RunOptions struct {
	WorkDir     string
	KeepSession bool   // true ise worker'ın önceki oturumu devam ettirilir
	SessionID   string // boş değilse KeepSession'a bakılmadan bu oturum devam ettirilir
	TaskLabel   string
	OnEvent     func(cli.Event)
}

// Run worker'ın CLI'ını bir prompt ile çalıştırır. Worker'ı çağıran Acquire etmiş olmalı.
func (w *Worker) Run(ctx context.Context, prompt string, opt RunOptions) (cli.Result, error) {
	w.mu.Lock()
	w.task = opt.TaskLabel
	w.activity, w.actKind = "başlıyor", "start"
	sid := opt.SessionID
	if sid == "" && opt.KeepSession {
		sid = w.sessionID
	}
	w.mu.Unlock()

	req := cli.Request{
		Prompt:    prompt,
		Model:     w.Lane.Model,
		SessionID: sid,
		WorkDir:   opt.WorkDir,
		ExtraArgs: w.Lane.ExtraArgs,
		Env:       w.Lane.Env,
		Binary:    w.Lane.Binary,
	}

	res, err := cli.Run(ctx, w.Lane.Adapter, req, func(ev cli.Event) {
		w.noteActivity(ev)
		if opt.OnEvent != nil {
			opt.OnEvent(ev)
		}
	})

	w.mu.Lock()
	defer w.mu.Unlock()
	if res.SessionID != "" {
		w.sessionID = res.SessionID
	}
	w.stats.Tasks++
	w.stats.Usage.Add(res.Usage)
	w.stats.CostUSD += res.CostUSD
	w.activity, w.actKind = "", ""
	w.task = ""
	if err != nil || res.IsError {
		w.stats.Failures++
		w.lastErr = res.ErrMsg
		if err != nil && w.lastErr == "" {
			w.lastErr = err.Error()
		}
	} else {
		w.lastErr = ""
	}
	return res, err
}

func (w *Worker) noteActivity(ev cli.Event) {
	var a, kind string
	switch ev.Kind {
	case cli.EventText:
		a, kind = firstLine(ev.Text, 100), "text"
	case cli.EventTool:
		a, kind = "araç: "+ev.Text, "tool"
	default:
		return
	}
	if a == "" {
		return
	}
	w.SetActivity(kind, a)
}

// SetActivity worker'ın o an ne yaptığını arayüzler için kaydeder (CLI turu dışındaki işler dahil).
func (w *Worker) SetActivity(kind, text string) {
	w.mu.Lock()
	w.activity, w.actKind = text, kind
	w.mu.Unlock()
}

func firstLine(s string, n int) string {
	for i, r := range s {
		if r == '\n' {
			s = s[:i]
			break
		}
	}
	if r := []rune(s); len(r) > n {
		return string(r[:n]) + "…"
	}
	return s
}

// Pool worker'ları tutar ve atomik olarak kiralar.
type Pool struct {
	mu      sync.Mutex
	workers []*Worker
	freed   chan struct{} // bir worker serbest kalınca kapatılıp yenilenir
}

func New() *Pool {
	return &Pool{freed: make(chan struct{})}
}

// Add lane için n worker ekler. Id'ler lane bazında sıralı ve çakışmasızdır.
func (p *Pool) Add(lane *Lane, n int) []*Worker {
	p.mu.Lock()
	defer p.mu.Unlock()
	existing := 0
	for _, w := range p.workers {
		if w.Lane.Key() == lane.Key() {
			existing++
		}
	}
	var added []*Worker
	for i := 0; i < n; i++ {
		w := &Worker{
			ID:     fmt.Sprintf("%s-%s-%d", lane.Provider, lane.Account, existing+i+1),
			Lane:   lane,
			status: StatusIdle,
		}
		p.workers = append(p.workers, w)
		added = append(added, w)
	}
	return added
}

// Filter bir lane'in seçilebilir olup olmadığını söyler (ör. breaker açık mı).
type Filter func(*Lane) bool

// TryAcquire uygun ilk boş worker'ı busy yapıp döndürür; yoksa nil.
// Öncelik: order listesindeki provider sırası; listede olmayanlar en sona.
func (p *Pool) TryAcquire(order []string, ok Filter) *Worker {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, prov := range order {
		if w := p.pickLocked(func(w *Worker) bool { return w.Lane.Provider == prov }, ok); w != nil {
			return w
		}
	}
	return p.pickLocked(func(*Worker) bool { return true }, ok)
}

// pickLocked eşleşen boş worker'lar arasından, yükü en az olan lane'dekini seçer.
// Böylece aynı provider'ın birden fazla hesabı varsa iş hesaplara yayılır.
func (p *Pool) pickLocked(match func(*Worker) bool, ok Filter) *Worker {
	busy := map[string]int{}
	for _, w := range p.workers {
		w.mu.Lock()
		if w.status == StatusBusy {
			busy[w.Lane.Key()]++
		}
		w.mu.Unlock()
	}
	var best *Worker
	for _, w := range p.workers {
		if !match(w) || (ok != nil && !ok(w.Lane)) {
			continue
		}
		w.mu.Lock()
		idle := w.status == StatusIdle
		w.mu.Unlock()
		if idle && (best == nil || busy[w.Lane.Key()] < busy[best.Lane.Key()]) {
			best = w
		}
	}
	if best != nil {
		best.mu.Lock()
		best.status = StatusBusy
		best.mu.Unlock()
	}
	return best
}

// Acquire boş worker çıkana kadar bekler. ctx iptal olursa hata döner.
// recheck, beklerken lane durumları değişebileceği için periyodik yeniden deneme aralığıdır
// (ör. breaker cooldown'u bitince).
func (p *Pool) Acquire(ctx context.Context, order []string, ok Filter, recheck time.Duration) (*Worker, error) {
	if recheck <= 0 {
		recheck = time.Second
	}
	t := time.NewTicker(recheck)
	defer t.Stop()
	for {
		p.mu.Lock()
		freed := p.freed
		p.mu.Unlock()

		if w := p.TryAcquire(order, ok); w != nil {
			return w, nil
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-freed:
		case <-t.C:
		}
	}
}

// Release worker'ı boşa çıkarır ve bekleyenleri uyandırır.
func (p *Pool) Release(w *Worker) {
	w.mu.Lock()
	w.status = StatusIdle
	w.task, w.activity, w.actKind = "", "", ""
	w.mu.Unlock()

	p.mu.Lock()
	close(p.freed)
	p.freed = make(chan struct{})
	p.mu.Unlock()
}

// Workers anlık kopya döndürür.
func (p *Pool) Workers() []WorkerInfo {
	p.mu.Lock()
	ws := append([]*Worker(nil), p.workers...)
	p.mu.Unlock()
	out := make([]WorkerInfo, len(ws))
	for i, w := range ws {
		out[i] = w.Info()
	}
	return out
}

// Providers pool'daki benzersiz provider isimleri (ekleme sırasıyla).
func (p *Pool) Providers() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	seen := map[string]bool{}
	var out []string
	for _, w := range p.workers {
		if !seen[w.Lane.Provider] {
			seen[w.Lane.Provider] = true
			out = append(out, w.Lane.Provider)
		}
	}
	return out
}
