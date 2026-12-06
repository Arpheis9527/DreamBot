//go:build !windows

package main

// ensureDesktopShortcut 在非 Windows 平台上不做任何事。
func ensureDesktopShortcut(exe string) error { return nil }
