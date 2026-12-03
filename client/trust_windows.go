//go:build windows

package main

import (
	"os/exec"
	"syscall"
)

// runTrustHelper adds the certificate to the current Windows user's root store.
// The console window is hidden: a GUI-subsystem build has none, and a window
// flashing up for a second looks like a crash to most users.
func runTrustHelper(certPath string) (string, error) {
	cmd := exec.Command("certutil", "-user", "-addstore", "-f", "Root", certPath)
	cmd.SysProcAttr = &syscall.SysProcAttr{
		HideWindow:    true,
		CreationFlags: 0x08000000, // CREATE_NO_WINDOW
	}
	output, err := cmd.CombinedOutput()
	return string(output), err
}
