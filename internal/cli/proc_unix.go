//go:build unix

package cli

import (
	"os/exec"
	"syscall"
)

// setProcessGroup CLI'ı kendi process grubunda başlatır; iptalde tüm grup öldürülür.
// Böylece agent'ın açtığı test, build gibi alt process'ler yetim kalmaz.
func setProcessGroup(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return nil
		}
		return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}
}
