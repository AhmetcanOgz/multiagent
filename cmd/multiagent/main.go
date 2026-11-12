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
		fmt.Fprintln(os.Stderr, "hata:", err)
		os.Exit(1)
	}
}

func run() error {
	cfgPath := flag.String("config", "", "konfigürasyon dosyası (varsayılan: ./multiagent.yaml)")
	verboseFlag := flag.Bool("v", false, "agent'ların araç çağrılarını logla (TUI ve run)")
	webFlag := flag.Bool("web", false, "agent'ları tarayıcıda canlı ofis olarak göster")
	webAddr := flag.String("web-addr", "127.0.0.1:7777", "-web için dinlenecek adres")
	flag.Usage = func() {
		fmt.Fprintf(os.Stderr, "kullanım: multiagent [-config dosya] [-v] [-web] [run [-v] \"görev\" | check | init]\n\n")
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
		path = "varsayılanlar"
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
		fs.BoolVar(&verbose, "v", verbose, "agent'ların araç çağrılarını logla")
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
			return fmt.Errorf("web arayüzü başlatılamadı: %w", err)
		}
		defer ln.Close()
		go func() { _ = http.Serve(ln, web.Handler(o, cfg.WorkDir)) }()
		url := "http://" + ln.Addr().String()
		fmt.Fprintln(os.Stderr, "ofis:", url)
		title += "   ofis: " + url
	}

	if headless {
		task := strings.TrimSpace(strings.Join(args[1:], " "))
		if task == "" {
			return errors.New(`görev boş: multiagent run "yapılacak iş"`)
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
		return fmt.Errorf("bilinmeyen komut %q", args[0])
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

// syncAntigravity commands listesini agy'nin ayar dosyasıyla eşitler.
func syncAntigravity(cfg *config.Config) {
	p, ok := cfg.Providers["antigravity"]
	if !ok || !p.IsEnabled() {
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
		fmt.Fprintf(os.Stderr, "uyarı: antigravity izinleri yazılamadı: %v\n", err)
	case added+removed > 0:
		fmt.Fprintf(os.Stderr, "antigravity izinleri: %d kural eklendi, %d kural silindi (%s)\n", added, removed, path)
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
		return fmt.Errorf("CLI bulunamadı: %s\nKur ya da config'de \"enabled: false\" yap. Ayrıntı: multiagent check",
			strings.Join(missing, ", "))
	}
	return nil
}

func check(cfg *config.Config, path string) error {
	fmt.Printf("konfigürasyon: %s\nworkdir: %s\npriority: %s\n\n", path, cfg.WorkDir, strings.Join(cfg.Priority, " → "))
	bad := false
	for _, n := range providerOrder(cfg) {
		pc := cfg.Providers[n]
		bin := binaryOf(cfg, n)
		loc, err := exec.LookPath(bin)
		status := "ok  " + loc
		if err != nil {
			status, bad = "YOK "+bin, true
		}
		model := pc.Model
		if model == "" {
			model = "CLI varsayılanı"
		}
		fmt.Printf("%-7s %s\n        model: %s, hesap başına %d agent\n", n, status, model, pc.Agents)
		for _, a := range pc.Accounts {
			fmt.Printf("        hesap %-10s %s\n", a.Name, strings.Join(a.EnvList(), " "))
		}
	}
	if cfg.Planner.Provider == "none" {
		fmt.Println("\nplanlayıcı: kapalı (görevler bölünmez)")
	} else {
		fmt.Printf("\nplanlayıcı: %s/%s model=%q, %d kelimeden kısa görevlerde atlanır\n",
			cfg.Planner.Provider, cfg.Planner.Account, cfg.Planner.Model, *cfg.Planner.MinWords)
	}
	if cfg.Verify != "" {
		fmt.Printf("doğrulama: %s\n", cfg.Verify)
	}
	if n, d := len(cfg.Commands.Allow), len(cfg.Commands.Deny); n+d > 0 {
		fmt.Printf("komut izinleri: %d izinli, %d yasak önek (claude ve antigravity)\n", n, d)
	}
	if bad {
		return errors.New("bazı CLI'lar eksik")
	}
	return nil
}

func writeExample() error {
	const name = "multiagent.yaml"
	if _, err := os.Stat(name); err == nil {
		return fmt.Errorf("%s zaten var", name)
	}
	if err := os.WriteFile(name, exampleConfig, 0o644); err != nil {
		return err
	}
	fmt.Println(name, "oluşturuldu")
	return nil
}
