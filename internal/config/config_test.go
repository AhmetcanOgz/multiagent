package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func write(t *testing.T, body string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "multiagent.yaml")
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestDefaults(t *testing.T) {
	c := Default()
	if got := strings.Join(c.Priority, ","); got != "claude,codex,antigravity" {
		t.Errorf("priority = %s", got)
	}
	if c.Planner.Provider != "claude" || c.Planner.Account != "default" {
		t.Errorf("planner = %+v", c.Planner)
	}
	if c.Limits.TaskTimeout != 30*time.Minute || c.Limits.MaxAttempts != 3 || !*c.Synthesize {
		t.Errorf("limits = %+v", c.Limits)
	}
	if !filepath.IsAbs(c.WorkDir) {
		t.Errorf("workdir mutlak değil: %s", c.WorkDir)
	}
}

func TestExampleFileLoads(t *testing.T) {
	c, _, err := Load("../../cmd/multiagent/example.yaml")
	if err != nil {
		t.Fatal(err)
	}
	cl := c.Providers["claude"]
	if len(cl.Accounts) != 2 || cl.Agents != 2 || cl.Model != "sonnet" {
		t.Errorf("claude = %+v", cl)
	}
	home, _ := os.UserHomeDir()
	if got := cl.Accounts[1].EnvList(); len(got) != 1 || got[0] != "CLAUDE_CONFIG_DIR="+filepath.Join(home, ".claude-work") {
		t.Errorf("work env = %v", got)
	}
	if c.Limits.Cooldown != time.Minute || c.Limits.MaxCooldown != 30*time.Minute || c.Limits.SoftUtilization != 0.9 {
		t.Errorf("limits = %+v", c.Limits)
	}
	if c.Planner.Model != "opus" || c.Planner.Account != "personal" {
		t.Errorf("planner = %+v", c.Planner)
	}
}

func TestDisabledProviderLeavesPriority(t *testing.T) {
	c, _, err := Load(write(t, `
providers:
  claude: {agents: 3}
  codex: {enabled: false}
`))
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(c.Priority, ","); got != "claude" {
		t.Errorf("priority = %s", got)
	}
	if got := c.EnabledProviders(); len(got) != 1 {
		t.Errorf("enabled = %v", got)
	}
}

func TestPlannerNone(t *testing.T) {
	c, _, err := Load(write(t, "planner: {provider: none}\nproviders: {codex: {}}\n"))
	if err != nil {
		t.Fatal(err)
	}
	if c.Planner.Provider != "none" || c.Providers["codex"].Agents != 1 {
		t.Errorf("%+v", c)
	}
}

func TestErrors(t *testing.T) {
	cases := map[string]string{
		"bilinmeyen alan":     "providers:\n  claude:\n    agnets: 2\n",
		"bilinmeyen provider": "providers: {cursor: {}}\n",
		"priority dışı":       "providers: {claude: {}}\npriority: [codex]\n",
		"planner hesabı":      "planner: {provider: claude, account: yok}\nproviders: {claude: {}}\n",
		"tekrar hesap":        "providers: {claude: {accounts: [{name: a}, {name: a}]}}\n",
		"soft limit":          "limits: {soft_utilization: 2}\n",
		"hepsi kapalı":        "providers: {claude: {enabled: false}}\n",
		"bozuk süre":          "limits: {task_timeout: yarim-saat}\n",
	}
	for name, body := range cases {
		t.Run(name, func(t *testing.T) {
			if _, _, err := Load(write(t, body)); err == nil {
				t.Error("hata bekleniyordu")
			}
		})
	}
}

func TestVerifyCommand(t *testing.T) {
	c, _, err := Load(write(t, "verify: go test ./...\n"))
	if err != nil {
		t.Fatal(err)
	}
	if c.Verify != "go test ./..." {
		t.Errorf("verify = %q", c.Verify)
	}
}

func TestPlannerMinWords(t *testing.T) {
	if c := Default(); *c.Planner.MinWords != 12 {
		t.Errorf("varsayılan min_words = %d", *c.Planner.MinWords)
	}
	c, _, err := Load(write(t, "planner: {min_words: 0}\n"))
	if err != nil {
		t.Fatal(err)
	}
	if *c.Planner.MinWords != 0 {
		t.Errorf("min_words = %d", *c.Planner.MinWords)
	}
	if _, _, err := Load(write(t, "planner: {min_words: -1}\n")); err == nil {
		t.Error("negatif min_words kabul edildi")
	}
}

func TestAntigravityProvider(t *testing.T) {
	c, _, err := Load(write(t, "providers:\n  claude: {}\n  antigravity: {agents: 2}\n"))
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(c.Priority, ","); got != "claude,antigravity" {
		t.Errorf("priority = %s", got)
	}
	if _, _, err := Load(write(t, "providers:\n  antigravity:\n    accounts: [{name: a, home: ~/x}]\n")); err == nil {
		t.Error("antigravity için home kabul edildi")
	}
}

func TestCommandsBlock(t *testing.T) {
	c, _, err := Load(write(t, "commands:\n  allow: [go, git status]\n  deny: [sudo]\n"))
	if err != nil {
		t.Fatal(err)
	}
	if len(c.Commands.Allow) != 2 || c.Commands.Deny[0] != "sudo" {
		t.Errorf("commands = %+v", c.Commands)
	}
	clash := "commands: {allow: [go]}\nproviders:\n  claude:\n    extra_args: [--allowedTools, \"Bash(go *)\"]\n"
	if _, _, err := Load(write(t, clash)); err == nil {
		t.Error("commands ile --allowedTools birlikte kabul edildi")
	}
	if _, _, err := Load(write(t, "commands: {allow: [\"  \"]}\n")); err == nil {
		t.Error("boş komut kabul edildi")
	}
}
