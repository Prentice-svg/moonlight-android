//go:build !windows && !darwin

package autostart

import "errors"

func Enable(_ ...string) error { return errors.New("autostart UI not supported on this OS") }
func Disable() error           { return nil }
func IsEnabled() bool          { return false }
