package cli

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"sync"
	"time"
)

// Result tek bir CLI çağrısının toplu sonucu.
type Result struct {
	Text      string
	SessionID string
	Usage     Usage
	CostUSD   float64
	IsError   bool
	ErrMsg    string
	RateLimit *RateLimitInfo // son görülen limit bilgisi (yoksa nil)
	Denied    string         // tur izin reddi yüzünden kesildiyse reddedilen araç çağrısı
	ToolCalls int
	Duration  time.Duration
}

// RateLimited sonuç limit nedeniyle mi başarısız oldu.
func (r Result) RateLimited() bool {
	return r.RateLimit != nil && r.RateLimit.Limited
}

// ErrNoResult process çıktı ama tamamlanmış bir tur raporlamadı.
var ErrNoResult = errors.New("cli: process exited without sending a result event")

// ErrNotStarted CLI process'i hiç başlatılamadı (binary yok, çalıştırma izni yok); tekrar denemek anlamsız.
var ErrNotStarted = errors.New("cli: process could not be started")

// maxLine bir JSONL satırı için üst sınır. Araç çıktıları büyük olabilir.
const maxLine = 16 << 20

// Run CLI'ı bir kez çalıştırır, event'leri onEvent'e iletir ve sonucu toplar.
// ctx iptal edilirse process grubu (CLI'ın açtığı alt process'ler dahil) öldürülür.
// onEvent nil olabilir; tek goroutine'den sırayla çağrılır.
func Run(ctx context.Context, a Adapter, req Request, onEvent func(Event)) (Result, error) {
	bin := req.Binary
	if bin == "" {
		bin = a.DefaultBinary()
	}

	cmd := exec.CommandContext(ctx, bin, a.Args(req)...)
	cmd.Dir = req.WorkDir
	cmd.Env = append(cmd.Environ(), req.Env...)
	setProcessGroup(cmd)
	cmd.WaitDelay = 5 * time.Second

	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return Result{}, err
	}
	var stderr tailBuffer
	cmd.Stderr = &stderr

	start := time.Now()
	if err := cmd.Start(); err != nil {
		return Result{}, fmt.Errorf("could not start %s: %w: %w", bin, ErrNotStarted, err)
	}

	var (
		res       Result
		text      strings.Builder
		gotResult bool
		lastTool  string
	)
	sc := bufio.NewScanner(stdout)
	sc.Buffer(make([]byte, 64<<10), maxLine)
	for sc.Scan() {
		for _, ev := range a.ParseLine(sc.Bytes()) {
			res.Usage.Add(ev.Usage)
			switch ev.Kind {
			case EventInit:
				if ev.SessionID != "" {
					res.SessionID = ev.SessionID
				}
			case EventText:
				// Tam mesajlar arasına satır koy, delta'ları birleştir.
				if !ev.Delta && text.Len() > 0 {
					text.WriteString("\n")
				}
				text.WriteString(ev.Text)
			case EventTool:
				res.ToolCalls++
				lastTool = ev.Text
			case EventRateLimit:
				res.RateLimit = ev.RateLimit
			case EventError:
				res.ErrMsg = ev.Text
				if ev.RateLimit != nil {
					res.RateLimit = ev.RateLimit
				}
			case EventResult:
				gotResult = true
				if ev.Denied {
					res.Denied = lastTool
					if res.Denied == "" {
						res.Denied = "unknown command"
					}
				}
				res.CostUSD += ev.CostUSD
				if ev.SessionID != "" {
					res.SessionID = ev.SessionID
				}
				if ev.IsError {
					res.IsError = true
					if ev.Text != "" {
						res.ErrMsg = ev.Text
					}
				} else if ev.Text != "" {
					// Claude son cevabı result alanında da verir; bu en güvenilir kaynak.
					text.Reset()
					text.WriteString(ev.Text)
				}
				if ev.RateLimit != nil {
					res.RateLimit = ev.RateLimit
				}
			}
			if onEvent != nil {
				onEvent(ev)
			}
		}
	}
	scanErr := sc.Err()
	waitErr := cmd.Wait()

	res.Text = strings.TrimSpace(text.String())
	res.Duration = time.Since(start)

	if ctx.Err() != nil {
		return res, ctx.Err()
	}
	if scanErr != nil {
		return res, fmt.Errorf("could not read output: %w", scanErr)
	}

	// stderr'de limit izi varsa ve event'lerde yoksa yakala.
	if res.RateLimit == nil && LooksRateLimited(stderr.String()) {
		res.RateLimit = &RateLimitInfo{Limited: true}
	}

	if waitErr != nil && !gotResult {
		msg := strings.TrimSpace(stderr.String())
		if res.ErrMsg != "" {
			msg = res.ErrMsg
		}
		res.IsError = true
		res.ErrMsg = msg
		return res, fmt.Errorf("%s: %w: %s", a.Name(), waitErr, msg)
	}
	if !gotResult {
		res.IsError = true
		return res, ErrNoResult
	}
	if res.IsError && res.ErrMsg == "" {
		res.ErrMsg = strings.TrimSpace(stderr.String())
	}
	return res, nil
}

// tailBuffer stderr'in yalnızca son 8KB'ını tutar.
type tailBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

const tailMax = 8 << 10

func (t *tailBuffer) Write(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.buf.Write(p)
	if over := t.buf.Len() - tailMax; over > 0 {
		t.buf.Next(over)
	}
	return len(p), nil
}

func (t *tailBuffer) String() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.buf.String()
}
