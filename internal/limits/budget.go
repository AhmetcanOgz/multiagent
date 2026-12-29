package limits

import (
	"fmt"
	"sync"
)

// Budget kaçak harcamayı durduran global sigorta.
// Not: abonelikli Claude da total_cost_usd raporlar (API eşdeğeri maliyet);
// Codex ve Antigravity maliyet raporlamaz, onlar için token limiti işe yarar.
type Budget struct {
	MaxCostUSD float64 // 0 = sınırsız
	MaxTokens  int     // 0 = sınırsız

	mu     sync.Mutex
	cost   float64
	tokens int
}

func (b *Budget) Add(costUSD float64, tokens int) {
	b.mu.Lock()
	b.cost += costUSD
	b.tokens += tokens
	b.mu.Unlock()
}

// Check budget exceededysa açıklayıcı hata döndürür.
func (b *Budget) Check() error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.MaxCostUSD > 0 && b.cost >= b.MaxCostUSD {
		return fmt.Errorf("budget exceeded: $%.2f / $%.2f", b.cost, b.MaxCostUSD)
	}
	if b.MaxTokens > 0 && b.tokens >= b.MaxTokens {
		return fmt.Errorf("token budget exceeded: %d / %d", b.tokens, b.MaxTokens)
	}
	return nil
}

func (b *Budget) Spent() (costUSD float64, tokens int) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.cost, b.tokens
}
