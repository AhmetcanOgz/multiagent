// Package cli, terminal agent CLI'larını (Claude Code, Codex, Antigravity CLI)
// headless JSON modunda çalıştırır ve çıktılarını ortak bir event modeline çevirir.
//
// Neden headless: bu CLI'lar etkileşimli modda TTY bekler, stdin/stdout pipe ile
// sürülemezler. Her biri "tek prompt al, JSONL event bas, çık" modunu destekler.
// Bir görevin bittiğini anlamak için heuristic yok: result event'i ya da process
// çıkışı yeterli. Konuşma sürekliliği session id + resume ile sağlanır.
package cli

import (
	"encoding/json"
	"strings"
	"time"
)

// Request tek bir CLI çağrısını tanımlar.
type Request struct {
	Prompt    string
	Model     string // boşsa CLI'ın varsayılanı
	SessionID string // doluysa bu oturum devam ettirilir
	// NewSessionID, yeni oturumu bilinen bir id ile başlatmak için (destekleyen CLI'larda).
	NewSessionID string
	WorkDir      string
	ExtraArgs    []string
	Env          []string // "KEY=VALUE"
	Binary       string   // boşsa adapter'ın varsayılanı
}

// EventKind bir event'in türü.
type EventKind int

const (
	EventInit      EventKind = iota // oturum başladı, SessionID dolu
	EventText                       // asistan metni (tam mesaj veya delta)
	EventTool                       // agent bir araç kullandı (bilgi amaçlı)
	EventRateLimit                  // provider limit bilgisi gönderdi
	EventResult                     // tur bitti, sonuç alanları dolu
	EventError                      // hata (ölümcül olmayabilir)
)

// Usage token kullanımı.
type Usage struct {
	InputTokens  int
	OutputTokens int
	CachedTokens int
}

func (u Usage) Total() int { return u.InputTokens + u.OutputTokens }

func (u *Usage) Add(o Usage) {
	u.InputTokens += o.InputTokens
	u.OutputTokens += o.OutputTokens
	u.CachedTokens += o.CachedTokens
}

// RateLimitInfo provider'ın bildirdiği limit durumu.
type RateLimitInfo struct {
	Limited     bool      // istek reddedildi mi
	ResetsAt    time.Time // sıfır olabilir
	Utilization float64   // 0..1, bilinmiyorsa 0
	Window      string    // örn: "five_hour"
}

// Event adapter'ın bir JSONL satırından ürettiği normalize edilmiş olay.
type Event struct {
	Kind      EventKind
	Text      string
	Delta     bool // Text bir parça mı (true) yoksa tam mesaj mı (false)
	SessionID string
	Usage     Usage
	CostUSD   float64
	IsError   bool
	Denied    bool // tur, izin verilmeyen bir araç çağrısı yüzünden kesildi
	RateLimit *RateLimitInfo
}

// Adapter bir CLI'ın komut satırını kurar ve çıktısını parse eder.
type Adapter interface {
	Name() string
	DefaultBinary() string
	// Args binary hariç argüman listesini döndürür.
	Args(req Request) []string
	// ParseLine bir stdout satırını event'lere çevirir. Tanınmayan satırlar nil döner.
	ParseLine(line []byte) []Event
}

// ForProvider isimden adapter döndürür.
func ForProvider(name string) (Adapter, bool) {
	switch name {
	case "claude":
		return Claude{}, true
	case "codex":
		return Codex{}, true
	case "antigravity":
		return Antigravity{}, true
	}
	return nil, false
}

// LooksRateLimited bir hata metninin limit kaynaklı olup olmadığını tahmin eder.
// Event'lerde açık limit bilgisi yoksa son çare olarak kullanılır.
func LooksRateLimited(msg string) bool {
	m := strings.ToLower(msg)
	for _, k := range []string{
		"rate limit", "rate_limit", "usage limit", "usage_limit",
		"429", "resource_exhausted", "quota", "too many requests", "limit reached",
	} {
		if strings.Contains(m, k) {
			return true
		}
	}
	return false
}

func decode(line []byte) (map[string]any, bool) {
	var m map[string]any
	if err := json.Unmarshal(line, &m); err != nil {
		return nil, false
	}
	return m, true
}

func str(m map[string]any, k string) string {
	s, _ := m[k].(string)
	return s
}

func num(m map[string]any, k string) float64 {
	f, _ := m[k].(float64)
	return f
}

func obj(m map[string]any, k string) map[string]any {
	o, _ := m[k].(map[string]any)
	return o
}

// toolText araç event'inin metni: araç adı ve varsa çalıştırılan komut (tek satır, kısaltılmış).
func toolText(name, command string) string {
	command = strings.TrimSpace(command)
	if command == "" {
		return name
	}
	first, _, more := strings.Cut(command, "\n")
	if r := []rune(first); len(r) > 160 {
		return name + ": " + string(r[:160]) + "…"
	}
	if more {
		first += " …"
	}
	return name + ": " + first
}
