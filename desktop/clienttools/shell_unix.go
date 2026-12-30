//go:build !windows

package clienttools

import (
	"errors"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"syscall"
	"time"
)

func buildPlatformShellCommand(shellPref, command string) (*exec.Cmd, string, error) {
	shellPath, shellName := resolveUnixShell(shellPref)
	if shellPath == "" {
		return nil, "", errors.New(ctT("ct.shell.unix_unavailable"))
	}
	cmd := exec.Command(shellPath, "-c", command)
	cmd.SysProcAttr = &syscall.SysProcAttr{
		Setpgid: true,
	}
	return cmd, shellName, nil
}

func resolveUnixShell(pref string) (path string, name string) {
	pickFirst := func(candidates ...struct {
		p string
		n string
	}) (string, string) {
		for _, c := range candidates {
			if st, err := os.Stat(c.p); err == nil && !st.IsDir() {
				return c.p, c.n
			}
			if lp, err := exec.LookPath(c.n); err == nil && lp != "" {
				return lp, c.n
			}
		}
		return "", ""
	}

	switch strings.ToLower(strings.TrimSpace(pref)) {
	case "zsh":
		return pickFirst(
			struct{ p, n string }{"/bin/zsh", "zsh"},
			struct{ p, n string }{"/usr/bin/zsh", "zsh"},
			struct{ p, n string }{"/bin/bash", "bash"},
			struct{ p, n string }{"/bin/sh", "sh"},
		)
	case "bash":
		return pickFirst(
			struct{ p, n string }{"/bin/bash", "bash"},
			struct{ p, n string }{"/usr/bin/bash", "bash"},
			struct{ p, n string }{"/bin/sh", "sh"},
		)
	case "sh":
		return pickFirst(
			struct{ p, n string }{"/bin/sh", "sh"},
		)
	default:
		if runtime.GOOS == "darwin" {
			return pickFirst(
				struct{ p, n string }{"/bin/zsh", "zsh"},
				struct{ p, n string }{"/bin/bash", "bash"},
				struct{ p, n string }{"/bin/sh", "sh"},
			)
		}
		return pickFirst(
			struct{ p, n string }{"/bin/bash", "bash"},
			struct{ p, n string }{"/bin/sh", "sh"},
		)
	}
}

type platformProcessHandle struct{}

func attachPlatformProcessHandle(_ *exec.Cmd) *platformProcessHandle { return nil }

func (h *platformProcessHandle) Close() {}

// killPlatformProcessTree terminates the entire Unix process group (-pgid) spawned
// with Setpgid: true, sending SIGTERM first and escalating to SIGKILL after a short grace period.
func killPlatformProcessTree(cmd *exec.Cmd, _ *platformProcessHandle, done <-chan struct{}) {
	if cmd == nil || cmd.Process == nil {
		return
	}
	pid := cmd.Process.Pid
	if pid <= 0 {
		return
	}
	// Send SIGTERM to the entire process group (-pid because Setpgid sets pgid == pid).
	_ = syscall.Kill(-pid, syscall.SIGTERM)

	timer := time.NewTimer(350 * time.Millisecond)
	defer timer.Stop()
	select {
	case <-done:
		return
	case <-timer.C:
	}

	// Escalate to SIGKILL on the entire process group to guarantee zero orphan descendants.
	_ = syscall.Kill(-pid, syscall.SIGKILL)
	_ = cmd.Process.Kill()
}
