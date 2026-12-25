//go:build windows

package clienttools

import (
	"errors"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"time"
)

func buildPlatformShellCommand(shellPref, command string) (*exec.Cmd, string, error) {
	pref := strings.ToLower(strings.TrimSpace(shellPref))
	var cmd *exec.Cmd
	var name string

	switch pref {
	case "cmd":
		cmdPath, err := exec.LookPath("cmd.exe")
		if err != nil {
			cmdPath = "cmd.exe"
		}
		cmd = exec.Command(cmdPath, "/C", command)
		name = "cmd"
	default:
		// Prefer PowerShell on Windows (auto / powershell), fallback to pwsh or cmd.exe.
		if psPath, err := exec.LookPath("powershell.exe"); err == nil && psPath != "" {
			cmd = exec.Command(psPath, "-NoProfile", "-NonInteractive", "-Command", command)
			name = "powershell"
		} else if pwshPath, err := exec.LookPath("pwsh.exe"); err == nil && pwshPath != "" {
			cmd = exec.Command(pwshPath, "-NoProfile", "-NonInteractive", "-Command", command)
			name = "powershell"
		} else if cmdPath, err := exec.LookPath("cmd.exe"); err == nil && cmdPath != "" {
			cmd = exec.Command(cmdPath, "/C", command)
			name = "cmd"
		} else {
			return nil, "", errors.New("未找到可用的 Windows Shell（powershell.exe / cmd.exe）")
		}
	}

	cmd.SysProcAttr = &syscall.SysProcAttr{
		HideWindow: true,
	}
	return cmd, name, nil
}

// killPlatformProcessTree terminates the spawned Windows shell and its entire descendant tree
// using taskkill /T /F /PID (zero CGO), with Process.Kill fallback.
func killPlatformProcessTree(cmd *exec.Cmd, done <-chan struct{}) {
	if cmd == nil || cmd.Process == nil {
		return
	}
	pid := cmd.Process.Pid
	if pid <= 0 {
		return
	}

	killCmd := exec.Command("taskkill", "/T", "/F", "/PID", strconv.Itoa(pid))
	killCmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
	_ = killCmd.Run()

	timer := time.NewTimer(300 * time.Millisecond)
	defer timer.Stop()
	select {
	case <-done:
		return
	case <-timer.C:
	}

	_ = cmd.Process.Kill()
}
