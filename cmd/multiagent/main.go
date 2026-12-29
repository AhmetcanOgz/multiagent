// multiagent: birden fazla terminal agent'ını (Claude Code, Codex, Antigravity CLI)
// bir orchestrator altında paralel çalıştırır.
//
//	multiagent                  TUI
//	multiagent -web             TUI + tarayıcıda canlı ofis (http://127.0.0.1:7777)
//	multiagent run [-v] "görev" arayüzsüz çalıştır, raporu stdout'a yaz (-v: araç çağrılarını logla)
//	multiagent check            CLI'ları ve konfigürasyonu kontrol et
//	multiagent init             örnek multiagent.yaml oluştur
package main

import (
	"context"
	_ "embed"
	"errors"
	"flag"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/AhmetcanOgz/multiagent/internal/cli"
	"github.com/AhmetcanOgz/multiagent/internal/config"
	"github.com/AhmetcanOgz/multiagent/internal/limits"
	"github.com/AhmetcanOgz/multiagent/internal/orchestrator"
	"github.com/AhmetcanOgz/multiagent/internal/pool"
	"github.com/AhmetcanOgz/multiagent/internal/tui"
	"github.com/AhmetcanOgz/multiagent/internal/web"
)

//go:embed example.yaml
var exampleConfig []byte

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
}

func run() error {
	cfgPath := flag.String("config", "", "config file (default: ./multiagent.yaml)")
	verboseFlag := flag.Bool("v", false, "log the agents' tool calls (TUI and run)")
	webFlag := flag.Bool("web", false, "show the agents as a live office in the browser")
	webAddr := flag.String("web-addr", "127.0.0.1:7777", "listen address for -web")
	flag.Usage = func() {
		fmt.Fprintf(os.Stderr, "usage: multiagent [-config file] [-v] [-web] [run [-v] \"task\" | check | init]\n\n")
		flag.PrintDefaults()
	}
	flag.Parse()
	args := flag.Args()

	if len(args) > 0 && args[0] == "init" {
		return writeExample()
	}

	cfg, path, err := config.Load(*cfgPath)
	if err != nil {
		return err
	}
	if path == "" {
		path = "defaults"
	}

	if len(args) > 0 && args[0] == "check" {
		return check(cfg, path)
	}
	if err := checkBinaries(cfg); err != nil {
		return err
	}

	syncAntigravity(cfg)

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	headless := len(args) > 0 && args[0] == "run"
	var echo func(orchestrator.LogEntry)
	verbose := *verboseFlag
	if headless {
		fs := flag.NewFlagSet("run", flag.ContinueOnError)
		fs.BoolVar(&verbose, "v", verbose, "log the agents' tool calls")
		if err := fs.Parse(args[1:]); err != nil {
			return err
		}
		args = append(args[:1], fs.Args()...)
		echo = func(e orchestrator.LogEntry) {
			fmt.Fprintf(os.Stderr, "%s %s\n", e.Time.Format("15:04:05"), e.Text)
		}
	}
	o := build(cfg, orchestrator.NewLogBuffer(1000, echo), verbose)

	title := cfg.WorkDir
	if *webFlag {
		ln, err := net.Listen("tcp", *webAddr)
		if err != nil {
			return fmt.Errorf("could not start the web interface: %w", err)
		}
		defer ln.Close()
		go func() { _ = http.Serve(ln, web.Handler(o, cfg.WorkDir)) }()
		url := "http://" + ln.Addr().String()
		fmt.Fprintln(os.Stderr, "office:", url)
		title += "   office: " + url
	}

	if headless {
		task := strings.TrimSpace(strings.Join(args[1:], " "))
		if task == "" {
			return errors.New(`empty task: multiagent run "what to do"`)
		}
		ji := o.Execute(ctx, task)
		fmt.Println(ji.Report)
		if ji.State != orchestrator.Done {
			return fmt.Errorf("%s: %s", ji.State, ji.Err)
		}
		return nil
	}
	if len(args) > 0 {
		flag.Usage()
		return fmt.Errorf("unknown command %q", args[0])
	}
	return tui.Run(ctx, o, title)
}

// build konfigürasyondan pool, planlayıcı ve orchestrator'ı kurar.
func build(cfg *config.Config, log *orchestrator.LogBuffer, verbose bool) *orchestrator.Orchestrator {
	p := pool.New()
	lanes := map[string]*pool.Lane{}
	notes := map[string]string{}

	for _, name := range providerOrder(cfg) {
		pc := cfg.Providers[name]
		adapter, _ := cli.ForProvider(name)
		notes[name] = pc.Notes
		for _, acc := range pc.Accounts {
			lane := &pool.Lane{
				Provider: name, Account: acc.Name, Adapter: adapter, Binary: pc.Binary,
				Model: pc.Model, ExtraArgs: pc.ExtraArgs, Env: acc.EnvList(),
			}
			// Codex komut listesiyle değil sandbox ile sınırlanır.
			if name != "codex" {
				lane.AllowedCommands = cfg.Commands.Allow
			}
			if name == "claude" {
				perms := cli.ClaudePermissionArgs(cfg.Commands.Allow, cfg.Commands.Deny)
				lane.ExtraArgs = append(append([]string(nil), pc.ExtraArgs...), perms...)
			}
			lanes[lane.Key()] = lane
			p.Add(lane, pc.Agents)
		}
	}

	var planner *pool.Worker
	if cfg.Planner.Provider != "none" {
		base := lanes[cfg.Planner.Provider+"/"+cfg.Planner.Account]
		pl := *base // aynı hesap: breaker anahtarı ortak, limitler birlikte izlenir
		if cfg.Planner.Model != "" {
			pl.Model = cfg.Planner.Model
		}
		if cfg.Planner.ExtraArgs != nil {
			pl.ExtraArgs = cfg.Planner.ExtraArgs
		}
		planner = pool.NewWorker("planner", &pl)
	}

	br := limits.NewBreaker(limits.BreakerConfig{
		Cooldown:         cfg.Limits.Cooldown,
		MaxCooldown:      cfg.Limits.MaxCooldown,
		FailureThreshold: cfg.Limits.FailureThreshold,
		SoftUtilization:  cfg.Limits.SoftUtilization,
	})
	bud := &limits.Budget{MaxCostUSD: cfg.Budget.MaxCostUSD, MaxTokens: cfg.Budget.MaxTokens}

	return orchestrator.New(p, planner, br, bud, orchestrator.Options{
		Priority:      cfg.Priority,
		ProviderNotes: notes,
		WorkDir:       cfg.WorkDir,
		TaskTimeout:   cfg.Limits.TaskTimeout,
		MaxAttempts:   cfg.Limits.MaxAttempts,
		MaxSubtasks:   cfg.Limits.MaxSubtasks,
		KeepSession:   cfg.KeepSession,
		Synthesize:    *cfg.Synthesize,
		Verify:        cfg.Verify,
		PlanMinWords:  *cfg.Planner.MinWords,
		Verbose:       verbose,
	}, log)
}

// syncAntigravity commands listesini agy'nin ayar dosyasıyla eşitler. Dosya tüm projelerde ortak olduğu için
// commands yazılmamışsa dokunmaz; açıkça boş yazılan liste (allow: []) daha önce eklenen kuralları siler.
func syncAntigravity(cfg *config.Config) {
	p, ok := cfg.Providers["antigravity"]
	if !ok || !p.IsEnabled() {
		return
	}
	if cfg.Commands.Allow == nil && cfg.Commands.Deny == nil {
		return
	}
	// agy hiç kurulmadıysa ayar dizinini biz oluşturmayalım.
	if _, err := os.Stat(filepath.Dir(cli.AntigravitySettingsPath())); err != nil {
		return
	}
	path := cli.AntigravitySettingsPath()
	added, removed, err := cli.SyncAntigravityPermissions(path, cfg.Commands.Allow, cfg.Commands.Deny)
	switch {
	case err != nil:
		fmt.Fprintf(os.Stderr, "warning: could not write antigravity permissions: %v\n", err)
	case added+removed > 0:
		fmt.Fprintf(os.Stderr, "antigravity permissions: %d rules added, %d rules removed (%s)\n", added, removed, path)
	}
}

// providerOrder önce priority listesi, sonra kalan etkin provider'lar.
func providerOrder(cfg *config.Config) []string {
	order := append([]string(nil), cfg.Priority...)
	for _, n := range cfg.EnabledProviders() {
		found := false
		for _, o := range order {
			found = found || o == n
		}
		if !found {
			order = append(order, n)
		}
	}
	return order
}

func binaryOf(cfg *config.Config, name string) string {
	if b := cfg.Providers[name].Binary; b != "" {
		return b
	}
	a, _ := cli.ForProvider(name)
	return a.DefaultBinary()
}

func checkBinaries(cfg *config.Config) error {
	var missing []string
	for _, n := range cfg.EnabledProviders() {
		if _, err := exec.LookPath(binaryOf(cfg, n)); err != nil {
			missing = append(missing, fmt.Sprintf("%s (%s)", n, binaryOf(cfg, n)))
		}
	}
	if len(missing) > 0 {
		return fmt.Errorf("CLI not found: %s\nInstall it or set \"enabled: false\" in the config. Details: multiagent check",
			strings.Join(missing, ", "))
	}
	return nil
}

func check(cfg *config.Config, path string) error {
	fmt.Printf("config: %s\nworkdir: %s\npriority: %s\n\n", path, cfg.WorkDir, strings.Join(cfg.Priority, " → "))
	bad := false
	for _, n := range providerOrder(cfg) {
		pc := cfg.Providers[n]
		bin := binaryOf(cfg, n)
		loc, err := exec.LookPath(bin)
		status := "ok  " + loc
		if err != nil {
			status, bad = "MISSING "+bin, true
		}
		model := pc.Model
		if model == "" {
			model = "CLI default"
		}
		fmt.Printf("%-7s %s\n        model: %s, agents per account: %d\n", n, status, model, pc.Agents)
		for _, a := range pc.Accounts {
			fmt.Printf("        account %-10s %s\n", a.Name, strings.Join(a.EnvList(), " "))
		}
	}
	if cfg.Planner.Provider == "none" {
		fmt.Println("\nplanner: off (tasks are not split)")
	} else {
		fmt.Printf("\nplanner: %s/%s model=%q, skipped for tasks shorter than %d words\n",
			cfg.Planner.Provider, cfg.Planner.Account, cfg.Planner.Model, *cfg.Planner.MinWords)
	}
	if cfg.Verify != "" {
		fmt.Printf("verify: %s\n", cfg.Verify)
	}
	if n, d := len(cfg.Commands.Allow), len(cfg.Commands.Deny); n+d > 0 {
		fmt.Printf("command permissions: %d allowed, %d denied prefixes (claude and antigravity)\n", n, d)
	}
	if bad {
		return errors.New("some CLIs are missing")
	}
	return nil
}

func writeExample() error {
	const name = "multiagent.yaml"
	if _, err := os.Stat(name); err == nil {
		return fmt.Errorf("%s already exists", name)
	}
	if err := os.WriteFile(name, exampleConfig, 0o644); err != nil {
		return err
	}
	fmt.Println(name, "created")
	return nil
}
