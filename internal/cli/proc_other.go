//go:build !unix

package cli

import "os/exec"

// Windows'ta process grubu yok; exec.CommandContext yalnızca ana process'i öldürür.
func setProcessGroup(cmd *exec.Cmd) {}
