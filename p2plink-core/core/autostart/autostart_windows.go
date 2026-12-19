//go:build windows

package autostart

import (
	"fmt"
	"os"
	"os/exec"
	"strings"
)

const regKey = `HKCU\Software\Microsoft\Windows\CurrentVersion\Run`
const regValue = `P2PRemoteLink`

// Enable registers the current executable in HKCU Run (requires zero admin/UAC privileges).
func Enable(args ...string) error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	cmdLine := fmt.Sprintf(`"%s"`, exe)
	for _, a := range args {
		cmdLine += " " + a
	}
	out, err := exec.Command("reg", "add", regKey, "/v", regValue, "/t", "REG_SZ", "/d", cmdLine, "/f").CombinedOutput()
	if err != nil {
		return fmt.Errorf("reg add failed: %v (%s)", err, strings.TrimSpace(string(out)))
	}
	return nil
}

// Disable removes the HKCU Run entry.
func Disable() error {
	_ = exec.Command("reg", "delete", regKey, "/v", regValue, "/f").Run()
	return nil
}

// IsEnabled checks whether the HKCU Run entry currently exists.
func IsEnabled() bool {
	err := exec.Command("reg", "query", regKey, "/v", regValue).Run()
	return err == nil
}
