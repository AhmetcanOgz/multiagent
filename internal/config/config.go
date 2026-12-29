// Package config YAML konfigürasyonunu okur, varsayılanları uygular ve doğrular.
package config

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/goccy/go-yaml"

	"github.com/AhmetcanOgz/multiagent/internal/cli"
)

// Account aynı provider'ın ayrı bir hesabı. Her CLI hesap dizinini env ile seçer:
//
//	claude: CLAUDE_CONFIG_DIR   codex: CODEX_HOME   (antigravity: bilinmiyor, env ile verilir)
//
// Her dizinde bir kez ilgili CLI ile giriş yapılır (ör. CLAUDE_CONFIG_DIR=~/.claude-is claude).
type Account struct {
	Name string            `yaml:"name"`
	Home string            `yaml:"home"` // kısayol: provider'ın hesap dizini env'ine yazılır
	Env  map[string]string `yaml:"env"`
}

type Provider struct {
	Enabled   *bool     `yaml:"enabled"`
	Binary    string    `yaml:"binary"`
	Agents    int       `yaml:"agents"` // hesap başına worker sayısı
	Model     string    `yaml:"model"`
	ExtraArgs []string  `yaml:"extra_args"`
	Notes     string    `yaml:"notes"` // planlayıcıya söylenen güçlü yönler
	Accounts  []Account `yaml:"accounts"`
}

func (p Provider) IsEnabled() bool { return p.Enabled == nil || *p.Enabled }

type Planner struct {
	Provider  string   `yaml:"provider"`
	Account   string   `yaml:"account"`
	Model     string   `yaml:"model"`
	ExtraArgs []string `yaml:"extra_args"`
	MinWords  *int     `yaml:"min_words"` // görev bundan az kelimeyse planlayıcı atlanır, 0 = hep planla
}

type Limits struct {
	TaskTimeout      time.Duration `yaml:"task_timeout"`
	MaxAttempts      int           `yaml:"max_attempts"`
	MaxSubtasks      int           `yaml:"max_subtasks"`
	Cooldown         time.Duration `yaml:"cooldown"`
	MaxCooldown      time.Duration `yaml:"max_cooldown"`
	FailureThreshold int           `yaml:"failure_threshold"`
	SoftUtilization  float64       `yaml:"soft_utilization"`
}

type Budget struct {
	MaxCostUSD float64 `yaml:"max_cost_usd"`
	MaxTokens  int     `yaml:"max_tokens"`
}

// Commands agent'ların çalıştırabileceği kabuk komutu önekleri (ör. "go", "git status").
// Claude için izin flag'lerine, Antigravity için ayar dosyasındaki kurallara çevrilir.
// Codex komut listesiyle değil sandbox ile sınırlanır.
type Commands struct {
	Allow []string `yaml:"allow"`
	Deny  []string `yaml:"deny"`
}

type Config struct {
	WorkDir     string              `yaml:"workdir"`
	Priority    []string            `yaml:"priority"`
	KeepSession bool                `yaml:"keep_session"`
	Synthesize  *bool               `yaml:"synthesize"`
	Verify      string              `yaml:"verify"`
	Commands    Commands            `yaml:"commands"`
	Planner     Planner             `yaml:"planner"`
	Providers   map[string]Provider `yaml:"providers"`
	Limits      Limits              `yaml:"limits"`
	Budget      Budget              `yaml:"budget"`
}

// homeEnv her provider'ın hesap dizini env değişkeni.
var homeEnv = map[string]string{
	"claude": "CLAUDE_CONFIG_DIR",
	"codex":  "CODEX_HOME",
}

// DefaultFiles path verilmezse sırayla aranan dosyalar.
var DefaultFiles = []string{"multiagent.yaml", "multiagent.yml"}

// Load path'i okur. path boşsa DefaultFiles aranır; hiçbiri yoksa varsayılanlar kullanılır.
// İkinci dönüş değeri okunan dosyanın yolu (varsayılanlarda "").
func Load(path string) (*Config, string, error) {
	if path == "" {
		for _, f := range DefaultFiles {
			if _, err := os.Stat(f); err == nil {
				path = f
				break
			}
		}
	}
	var c Config
	if path != "" {
		data, err := os.ReadFile(path)
		if err != nil {
			return nil, "", err
		}
		if err := yaml.UnmarshalWithOptions(data, &c, yaml.Strict()); err != nil {
			return nil, "", fmt.Errorf("%s: %s", path, yaml.FormatError(err, false, true))
		}
	}
	if err := c.normalize(); err != nil {
		if path != "" {
			return nil, "", fmt.Errorf("%s: %w", path, err)
		}
		return nil, "", err
	}
	return &c, path, nil
}

// Default dosya olmadan kullanılan konfigürasyon.
func Default() *Config {
	c := &Config{}
	_ = c.normalize()
	return c
}

func (c *Config) normalize() error {
	if len(c.Providers) == 0 {
		c.Providers = map[string]Provider{
			"claude":      {Agents: 2, Notes: "deep reasoning, architecture, careful refactors, code review"},
			"codex":       {Agents: 1, Notes: "fast implementation, writing tests, shell-heavy tasks"},
			"antigravity": {Agents: 1, Notes: "large context reading, documentation, summarizing"},
		}
	}
	for name, p := range c.Providers {
		if _, ok := cli.ForProvider(name); !ok {
			return fmt.Errorf("unknown provider %q (supported: claude, codex, antigravity)", name)
		}
		if p.Agents < 0 {
			return fmt.Errorf("%s: agents cannot be negative", name)
		}
		if p.Agents == 0 {
			p.Agents = 1
		}
		if len(p.Accounts) == 0 {
			p.Accounts = []Account{{Name: "default"}}
		}
		seen := map[string]bool{}
		for i, a := range p.Accounts {
			if a.Name == "" {
				a.Name = fmt.Sprintf("acc%d", i+1)
			}
			if seen[a.Name] {
				return fmt.Errorf("%s: duplicate account name %q", name, a.Name)
			}
			seen[a.Name] = true
			if a.Home != "" && homeEnv[name] == "" {
				return fmt.Errorf("%s: the home shortcut is not supported, set the account directory with env", name)
			}
			if a.Home != "" {
				if a.Env == nil {
					a.Env = map[string]string{}
				}
				a.Env[homeEnv[name]] = expandHome(a.Home)
			}
			p.Accounts[i] = a
		}
		c.Providers[name] = p
	}

	for _, cmd := range append(append([]string(nil), c.Commands.Allow...), c.Commands.Deny...) {
		if strings.TrimSpace(cmd) == "" {
			return fmt.Errorf("commands: a command cannot be empty")
		}
	}
	if len(c.Commands.Allow)+len(c.Commands.Deny) > 0 {
		for _, a := range c.Providers["claude"].ExtraArgs {
			if a == "--allowedTools" || a == "--disallowedTools" || a == "--allowed-tools" || a == "--disallowed-tools" {
				return fmt.Errorf("claude: %s cannot be used in extra_args when commands is set", a)
			}
		}
	}

	enabled := c.EnabledProviders()
	if len(enabled) == 0 {
		return fmt.Errorf("at least one provider must be enabled")
	}
	if len(c.Priority) == 0 {
		for _, p := range []string{"claude", "codex", "antigravity"} {
			if contains(enabled, p) {
				c.Priority = append(c.Priority, p)
			}
		}
	}
	for _, p := range c.Priority {
		if !contains(enabled, p) {
			return fmt.Errorf("priority: %q is not an enabled provider", p)
		}
	}

	if c.Planner.Provider == "" {
		c.Planner.Provider = c.Priority[0]
	}
	if c.Planner.Provider != "none" {
		pp, ok := c.Providers[c.Planner.Provider]
		if !ok || !pp.IsEnabled() {
			return fmt.Errorf("planner.provider: %q is not an enabled provider", c.Planner.Provider)
		}
		if c.Planner.Account == "" {
			c.Planner.Account = pp.Accounts[0].Name
		}
		found := false
		for _, a := range pp.Accounts {
			found = found || a.Name == c.Planner.Account
		}
		if !found {
			return fmt.Errorf("planner.account: %s has no account %q", c.Planner.Provider, c.Planner.Account)
		}
	}

	if c.Planner.MinWords == nil {
		n := 12
		c.Planner.MinWords = &n
	}
	if *c.Planner.MinWords < 0 {
		return fmt.Errorf("planner.min_words cannot be negative")
	}

	if c.WorkDir == "" {
		c.WorkDir = "."
	}
	abs, err := filepath.Abs(expandHome(c.WorkDir))
	if err != nil {
		return err
	}
	c.WorkDir = abs
	if c.Synthesize == nil {
		t := true
		c.Synthesize = &t
	}

	l := &c.Limits
	if l.TaskTimeout == 0 {
		l.TaskTimeout = 30 * time.Minute
	}
	if l.MaxAttempts == 0 {
		l.MaxAttempts = 3
	}
	if l.MaxSubtasks == 0 {
		l.MaxSubtasks = 8
	}
	if l.Cooldown == 0 {
		l.Cooldown = time.Minute
	}
	if l.MaxCooldown == 0 {
		l.MaxCooldown = 30 * time.Minute
	}
	if l.FailureThreshold == 0 {
		l.FailureThreshold = 3
	}
	if l.SoftUtilization == 0 {
		l.SoftUtilization = 0.9
	}
	if l.TaskTimeout < 0 || l.MaxAttempts < 0 || l.MaxSubtasks < 0 || l.Cooldown < 0 || l.MaxCooldown < 0 || l.FailureThreshold < 0 {
		return fmt.Errorf("limits: values cannot be negative")
	}
	if l.SoftUtilization < 0 || l.SoftUtilization > 1 {
		return fmt.Errorf("limits.soft_utilization must be between 0 and 1")
	}
	if c.Budget.MaxCostUSD < 0 || c.Budget.MaxTokens < 0 {
		return fmt.Errorf("budget: values cannot be negative")
	}
	return nil
}

// EnabledProviders etkin provider isimleri, alfabetik.
func (c *Config) EnabledProviders() []string {
	var out []string
	for n, p := range c.Providers {
		if p.IsEnabled() {
			out = append(out, n)
		}
	}
	sort.Strings(out)
	return out
}

// EnvList hesabın env'ini "KEY=VALUE" listesine çevirir (sıralı, deterministik).
func (a Account) EnvList() []string {
	var out []string
	for k, v := range a.Env {
		out = append(out, k+"="+v)
	}
	sort.Strings(out)
	return out
}

func expandHome(p string) string {
	if p == "~" || strings.HasPrefix(p, "~/") {
		if h, err := os.UserHomeDir(); err == nil {
			return filepath.Join(h, strings.TrimPrefix(p, "~"))
		}
	}
	return p
}

func contains(xs []string, x string) bool {
	for _, v := range xs {
		if v == x {
			return true
		}
	}
	return false
}
