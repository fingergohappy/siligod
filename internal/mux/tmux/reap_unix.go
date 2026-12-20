//go:build !windows

package tmux

import "syscall"

func terminatePID(pid int) {
	_ = syscall.Kill(pid, syscall.SIGTERM)
}

func killPID(pid int) {
	_ = syscall.Kill(pid, syscall.SIGKILL)
}

func pidAlive(pid int) bool {
	return syscall.Kill(pid, 0) == nil
}
