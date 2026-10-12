package cli

import (
	"context"
	"os/exec"
	"runtime"
	"strings"
	"time"
)

// RunShell komutu kabukta çalıştırır ve birleşik çıktısının sonunu (en fazla 8KB) döndürür.
// ctx iptal edilirse komutun process grubu öldürülür.
func RunShell(ctx context.Context, dir, command string) (string, error) {
	cmd := exec.CommandContext(ctx, "sh", "-c", command)
	if runtime.GOOS == "windows" {
		cmd = exec.CommandContext(ctx, "cmd", "/C", command)
	}
	cmd.Dir = dir
	setProcessGroup(cmd)
	cmd.WaitDelay = 5 * time.Second
	var out tailBuffer
	cmd.Stdout, cmd.Stderr = &out, &out
	err := cmd.Run()
	return strings.TrimSpace(out.String()), err
}
