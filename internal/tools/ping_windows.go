//go:build windows

package tools

import "syscall"

// sysProcAttr hides the console window for ping on Windows (CREATE_NO_WINDOW).
func sysProcAttr() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{HideWindow: true, CreationFlags: 0x08000000}
}
