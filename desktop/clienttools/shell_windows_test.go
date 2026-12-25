//go:build windows

package clienttools

func testProcessAlive(int) bool {
	return false
}

func testForceKillPID(int) {}
