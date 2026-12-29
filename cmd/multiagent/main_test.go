package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/AhmetcanOgz/multiagent/internal/cli"
	"github.com/AhmetcanOgz/multiagent/internal/config"
)

// commands yazılmamış bir config, başka bir projenin agy'ye eklediği kuralları silmemeli.
// Açıkça boş yazılmış liste ise kuralları temizler.
func TestSyncAntigravityOnlyWhenCommandsConfigured(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	settings := cli.AntigravitySettingsPath()
	if err := os.MkdirAll(filepath.Dir(settings), 0o755); err != nil {
		t.Fatal(err)
	}
	sync := func(yaml string) string {
		t.Helper()
		p := filepath.Join(t.TempDir(), "multiagent.yaml")
		if err := os.WriteFile(p, []byte(yaml), 0o600); err != nil {
			t.Fatal(err)
		}
		cfg, _, err := config.Load(p)
		if err != nil {
			t.Fatal(err)
		}
		syncAntigravity(cfg)
		b, err := os.ReadFile(settings)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}

	before := sync("commands: {allow: [go], deny: [sudo]}\n")
	if !strings.Contains(before, "command(go)") || !strings.Contains(before, "command(sudo)") {
		t.Fatalf("kurallar eklenmedi: %s", before)
	}
	for name, yaml := range map[string]string{"commands yok": "keep_session: false\n", "örnek config": string(exampleConfig)} {
		if after := sync(yaml); after != before {
			t.Errorf("%s: ayar dosyası değişti: %s", name, after)
		}
	}
	if after := sync("commands: {allow: []}\n"); strings.Contains(after, "command(") {
		t.Errorf("boş liste kuralları temizlemedi: %s", after)
	}
}
