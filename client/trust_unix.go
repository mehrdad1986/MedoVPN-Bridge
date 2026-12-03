//go:build !windows

package main

import (
	"fmt"
	"os/exec"
	"runtime"
)

// runTrustHelper adds the certificate to the system trust store. macOS and
// most Linux distributions require elevation, hence sudo; the terminal (or the
// launched terminal window on Linux) asks for the password.
func runTrustHelper(certPath string) (string, error) {
	var cmd *exec.Cmd
	if runtime.GOOS == "darwin" {
		cmd = exec.Command("sudo", "security", "add-trusted-cert", "-d", "-r", "trustRoot",
			"-k", "/Library/Keychains/System.keychain", certPath)
	} else {
		// No shell: pass every argument by argv so the certificate path can
		// never be reinterpreted as shell syntax.
		cpCmd := exec.Command("sudo", "cp", certPath, "/usr/local/share/ca-certificates/medofront-ca.crt")
		cpOutput, cpErr := cpCmd.CombinedOutput()
		if cpErr != nil {
			return string(cpOutput), fmt.Errorf("copying the certificate failed: %w", cpErr)
		}
		cmd = exec.Command("sudo", "update-ca-certificates")
		output, err := cmd.CombinedOutput()
		return string(cpOutput) + string(output), err
	}
	output, err := cmd.CombinedOutput()
	return string(output), err
}
