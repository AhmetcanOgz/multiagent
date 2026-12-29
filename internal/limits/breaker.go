// Package limits lane bazlı circuit breaker ve global harcama bütçesini içerir.
//
// Abonelik (OAuth) hesaplarında "kalan kota" API'si yok. Elimizdeki sinyaller:
//   - Claude'un rate_limit_event'i: pencere kullanım oranı ve sıfırlanma zamanı (proaktif)
//   - Limit hatası (429, usage limit, RESOURCE_EXHAUSTED): reaktif
//
// Breaker bu sinyallerle lane'i geçici olarak kapatır, orchestrator işi diğer lane'lere kaydırır.
package limits

import (
	"fmt"
	"sync"
	"time"

	"github.com/AhmetcanOgz/multiagent/internal/cli"
)

type BreakerConfig struct {
	Cooldown         time.Duration // ilk açılmada bekleme (resetsAt bilinmiyorsa)
	MaxCooldown      time.Duration // üstel artışın tavanı
	FailureThreshold int           // arka arkaya bu kadar normal hata olursa lane açılır
	SoftUtilization  float64       // bu oranın üstündeki lane'ler sona bırakılır (0 = kapalı)
}

func (c *BreakerConfig) defaults() {
	if c.Cooldown <= 0 {
		c.Cooldown = time.Minute
	}
	if c.MaxCooldown < c.Cooldown {
		c.MaxCooldown = 30 * time.Minute
	}
	if c.FailureThreshold <= 0 {
		c.FailureThreshold = 3
	}
}

type State string

const (
	Closed   State = "ok"
	Open     State = "cooldown"
	HalfOpen State = "probing"
)

// LaneState bir lane'in anlık durumu.
type LaneState struct {
	Key         string
	State       State
	OpenUntil   time.Time
	Reason      string
	Utilization float64
	Fails       int
}

type lane struct {
	openUntil   time.Time
	probing     bool
	backoff     time.Duration
	fails       int
	reason      string
	utilization float64
}

type Breaker struct {
	cfg   BreakerConfig
	mu    sync.Mutex
	lanes map[string]*lane
	now   func() time.Time
}

func NewBreaker(cfg BreakerConfig) *Breaker {
	cfg.defaults()
	return &Breaker{cfg: cfg, lanes: map[string]*lane{}, now: time.Now}
}

// SetClock testler için.
func (b *Breaker) SetClock(now func() time.Time) { b.now = now }

func (b *Breaker) get(key string) *lane {
	l, ok := b.lanes[key]
	if !ok {
		l = &lane{}
		b.lanes[key] = l
	}
	return l
}

// Allow lane'e yeni iş verilebilir mi. Cooldown bittiyse tek bir deneme (probe)
// izni verir; o deneme sonuçlanana kadar lane'e başka iş gitmez.
func (b *Breaker) Allow(key string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	l := b.get(key)
	if l.openUntil.IsZero() {
		return true
	}
	if b.now().Before(l.openUntil) || l.probing {
		return false
	}
	l.probing = true
	return true
}

// Peek Allow gibi ama probe hakkını tüketmez (sıralama ve görüntüleme için).
func (b *Breaker) Peek(key string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	l := b.get(key)
	return l.openUntil.IsZero() || (!b.now().Before(l.openUntil) && !l.probing)
}

// Hot lane soft limitin üstünde mi (diğer lane'ler varsa önce onlar kullanılmalı).
func (b *Breaker) Hot(key string) bool {
	if b.cfg.SoftUtilization <= 0 {
		return false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.get(key).utilization >= b.cfg.SoftUtilization
}

// Observe sonuca bakarak lane durumunu günceller. Orchestrator her denemeden sonra çağırır.
func (b *Breaker) Observe(key string, res cli.Result, err error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	l := b.get(key)
	l.probing = false

	if rl := res.RateLimit; rl != nil && rl.Utilization > 0 {
		l.utilization = rl.Utilization
	}

	switch {
	case res.RateLimited():
		var until time.Time
		if res.RateLimit.ResetsAt.After(b.now()) {
			until = res.RateLimit.ResetsAt
		} else {
			until = b.now().Add(b.nextBackoff(l))
		}
		l.openUntil = until
		l.reason = "rate limit"
	case err != nil || res.IsError:
		l.fails++
		if l.fails >= b.cfg.FailureThreshold {
			l.openUntil = b.now().Add(b.nextBackoff(l))
			l.reason = fmt.Sprintf("%d consecutive errors", l.fails)
		}
	default:
		l.fails = 0
		l.backoff = 0
		l.openUntil = time.Time{}
		l.reason = ""
	}
}

// Abort sonuçsuz biten (iptal edilen) bir denemenin probe hakkını geri verir.
func (b *Breaker) Abort(key string) {
	b.mu.Lock()
	b.get(key).probing = false
	b.mu.Unlock()
}

// ObserveRateLimit bir çalıştırma devam ederken gelen limit bilgisini işler (sadece kullanım oranı).
func (b *Breaker) ObserveRateLimit(key string, rl *cli.RateLimitInfo) {
	if rl == nil || rl.Utilization <= 0 {
		return
	}
	b.mu.Lock()
	b.get(key).utilization = rl.Utilization
	b.mu.Unlock()
}

func (b *Breaker) nextBackoff(l *lane) time.Duration {
	if l.backoff == 0 {
		l.backoff = b.cfg.Cooldown
	} else {
		l.backoff *= 2
	}
	if l.backoff > b.cfg.MaxCooldown {
		l.backoff = b.cfg.MaxCooldown
	}
	return l.backoff
}

// Snapshot tüm lane'lerin durumunu döndürür.
func (b *Breaker) Snapshot() map[string]LaneState {
	b.mu.Lock()
	defer b.mu.Unlock()
	out := make(map[string]LaneState, len(b.lanes))
	now := b.now()
	for k, l := range b.lanes {
		s := LaneState{Key: k, State: Closed, Utilization: l.utilization, Fails: l.fails, Reason: l.reason}
		if !l.openUntil.IsZero() {
			switch {
			case now.Before(l.openUntil):
				s.State, s.OpenUntil = Open, l.openUntil
			case l.probing:
				s.State = HalfOpen
			}
		}
		out[k] = s
	}
	return out
}
