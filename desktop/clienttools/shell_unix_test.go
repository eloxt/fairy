//go:build !windows

package clienttools

import "syscall"

func testProcessAlive(pid int) bool {
	return syscall.Kill(pid, 0) == nil
}

func testForceKillPID(pid int) {
	_ = syscall.Kill(pid, syscall.SIGKILL)
}
