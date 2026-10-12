// Package testutil testlerde sahte agent CLI'larını hazırlar.
package testutil

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sync"
	"testing"
)

var (
	buildOnce sync.Once
	buildDir  string
	buildErr  error
)

// FakeBin fakecli'yi bir kez derler ve claude/codex/antigravity adlı kopyalarının
// bulunduğu dizini döndürür. Lane.Binary bu dizindeki dosyalara işaret edebilir.
func FakeBin(t testing.TB) string {
	t.Helper()
	buildOnce.Do(func() {
		dir, err := os.MkdirTemp("", "fakecli")
		if err != nil {
			buildErr = err
			return
		}
		_, here, _, _ := runtime.Caller(0)
		src := filepath.Join(filepath.Dir(here), "fakecli")
		bin := filepath.Join(dir, "fakecli")
		cmd := exec.Command("go", "build", "-o", bin, ".")
		cmd.Dir = src
		if out, err := cmd.CombinedOutput(); err != nil {
			buildErr = &buildError{err, string(out)}
			return
		}
		for _, n := range []string{"claude", "codex", "antigravity"} {
			if err := os.Symlink(bin, filepath.Join(dir, n)); err != nil {
				buildErr = err
				return
			}
		}
		buildDir = dir
	})
	if buildErr != nil {
		t.Fatalf("fakecli derlenemedi: %v", buildErr)
	}
	return buildDir
}

type buildError struct {
	err error
	out string
}

func (e *buildError) Error() string { return e.err.Error() + "\n" + e.out }
