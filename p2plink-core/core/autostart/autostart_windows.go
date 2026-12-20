//go:build windows

package autostart

import (
	"fmt"
	"os"

	"golang.org/x/sys/windows/registry"
)

const (
	runKeyPath = `Software\Microsoft\Windows\CurrentVersion\Run`
	regValue   = `P2PRemoteLink`
)

// Enable registers the current executable in HKCU Run via native Win32 Registry API
// (zero subprocess spawning, zero console window flashes, zero admin/UAC required).
func Enable(args ...string) error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	cmdLine := fmt.Sprintf(`"%s"`, exe)
	for _, a := range args {
		cmdLine += " " + a
	}
	k, _, err := registry.CreateKey(registry.CURRENT_USER, runKeyPath, registry.SET_VALUE)
	if err != nil {
		return fmt.Errorf("open registry Run key: %w", err)
	}
	defer k.Close()
	if err := k.SetStringValue(regValue, cmdLine); err != nil {
		return fmt.Errorf("write registry Run value: %w", err)
	}
	return nil
}

// Disable removes the HKCU Run entry via native Win32 Registry API.
func Disable() error {
	k, err := registry.OpenKey(registry.CURRENT_USER, runKeyPath, registry.SET_VALUE)
	if err != nil {
		return nil
	}
	defer k.Close()
	_ = k.DeleteValue(regValue)
	return nil
}

// IsEnabled checks whether the HKCU Run entry currently exists without spawning any subprocess.
func IsEnabled() bool {
	k, err := registry.OpenKey(registry.CURRENT_USER, runKeyPath, registry.QUERY_VALUE)
	if err != nil {
		return false
	}
	defer k.Close()
	val, _, err := k.GetStringValue(regValue)
	return err == nil && val != ""
}
