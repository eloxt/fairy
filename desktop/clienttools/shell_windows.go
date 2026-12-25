//go:build windows

package clienttools

import (
	"errors"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	"unsafe"
)

const (
	winProcessSetQuota              = 0x0100
	winProcessTerminate             = 0x0001
	winJobObjectExtendedLimitInfoClass = 9
	winJobObjectLimitKillOnJobClose = 0x00002000
)

var (
	kernel32DLL                 = syscall.NewLazyDLL("kernel32.dll")
	procCreateJobObjectW        = kernel32DLL.NewProc("CreateJobObjectW")
	procSetInformationJobObject = kernel32DLL.NewProc("SetInformationJobObject")
	procAssignProcessToJobObj   = kernel32DLL.NewProc("AssignProcessToJobObject")
	procTerminateJobObject      = kernel32DLL.NewProc("TerminateJobObject")
	procOpenProcess             = kernel32DLL.NewProc("OpenProcess")
	procCloseHandle             = kernel32DLL.NewProc("CloseHandle")
)

type winJobObjectBasicLimitInfo struct {
	PerProcessUserTimeLimit int64
	PerJobUserTimeLimit     int64
	LimitFlags              uint32
	MinimumWorkingSetSize   uintptr
	MaximumWorkingSetSize   uintptr
	ActiveProcessLimit      uint32
	Affinity                uintptr
	PriorityClass           uint32
	SchedulingClass         uint32
}

type winIOCounters struct {
	ReadOperationCount  uint64
	WriteOperationCount uint64
	OtherOperationCount uint64
	ReadTransferCount   uint64
	WriteTransferCount  uint64
	OtherTransferCount  uint64
}

type winJobObjectExtendedLimitInfo struct {
	BasicLimitInformation winJobObjectBasicLimitInfo
	IoInfo                winIOCounters
	ProcessMemoryLimit    uintptr
	JobMemoryLimit        uintptr
	PeakProcessMemoryUsed uintptr
	PeakJobMemoryUsed     uintptr
}

type platformProcessHandle struct {
	mu  sync.Mutex
	job uintptr
}

func attachPlatformProcessHandle(cmd *exec.Cmd) *platformProcessHandle {
	if cmd == nil || cmd.Process == nil || cmd.Process.Pid <= 0 {
		return nil
	}
	job, _, _ := procCreateJobObjectW.Call(0, 0)
	if job == 0 {
		return nil
	}
	var info winJobObjectExtendedLimitInfo
	info.BasicLimitInformation.LimitFlags = winJobObjectLimitKillOnJobClose
	r1, _, _ := procSetInformationJobObject.Call(
		job,
		uintptr(winJobObjectExtendedLimitInfoClass),
		uintptr(unsafe.Pointer(&info)),
		unsafe.Sizeof(info),
	)
	if r1 == 0 {
		_, _, _ = procCloseHandle.Call(job)
		return nil
	}
	procHandle, _, _ := procOpenProcess.Call(
		uintptr(winProcessSetQuota|winProcessTerminate),
		0,
		uintptr(uint32(cmd.Process.Pid)),
	)
	if procHandle == 0 {
		_, _, _ = procCloseHandle.Call(job)
		return nil
	}
	assigned, _, _ := procAssignProcessToJobObj.Call(job, procHandle)
	_, _, _ = procCloseHandle.Call(procHandle)
	if assigned == 0 {
		_, _, _ = procCloseHandle.Call(job)
		return nil
	}
	return &platformProcessHandle{job: job}
}

func (h *platformProcessHandle) Terminate() bool {
	if h == nil {
		return false
	}
	h.mu.Lock()
	job := h.job
	h.job = 0
	h.mu.Unlock()
	if job == 0 {
		return false
	}
	r1, _, _ := procTerminateJobObject.Call(job, 1)
	_, _, _ = procCloseHandle.Call(job)
	return r1 != 0
}

func (h *platformProcessHandle) Close() {
	if h == nil {
		return
	}
	h.mu.Lock()
	job := h.job
	h.job = 0
	h.mu.Unlock()
	if job != 0 {
		_, _, _ = procCloseHandle.Call(job)
	}
}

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

// killPlatformProcessTree terminates the attached Win32 Job Object first (killing all
// descendant processes atomically even across reparenting), with taskkill /T /F /PID fallback.
func killPlatformProcessTree(cmd *exec.Cmd, handle *platformProcessHandle, done <-chan struct{}) {
	if handle != nil && handle.Terminate() {
		timer := time.NewTimer(300 * time.Millisecond)
		defer timer.Stop()
		select {
		case <-done:
			return
		case <-timer.C:
		}
	}
	if cmd == nil || cmd.Process == nil {
		return
	}
	pid := cmd.Process.Pid
	if pid > 0 {
		killCmd := exec.Command("taskkill", "/T", "/F", "/PID", strconv.Itoa(pid))
		killCmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
		_ = killCmd.Run()
	}

	timer := time.NewTimer(300 * time.Millisecond)
	defer timer.Stop()
	select {
	case <-done:
		return
	case <-timer.C:
	}

	_ = cmd.Process.Kill()
}
