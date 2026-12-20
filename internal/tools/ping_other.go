//go:build !windows

package tools

import "syscall"

// sysProcAttr is a no-op outside Windows.
func sysProcAttr() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{Setpgid: true}
}
