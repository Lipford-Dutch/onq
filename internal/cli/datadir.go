package cli

import "path/filepath"

// DefaultDataDir is the per-user data folder: $XDG_DATA_HOME or ~/.local/share
// on Linux, Application Support on macOS, %LocalAppData% on Windows.
func DefaultDataDir(goos string, getenv func(string) string) string {
	home := getenv("HOME")
	switch goos {
	case "darwin":
		return filepath.Join(home, "Library", "Application Support", "onq")
	case "windows":
		return filepath.Join(getenv("LocalAppData"), "onq")
	}
	if x := getenv("XDG_DATA_HOME"); x != "" {
		return filepath.Join(x, "onq")
	}
	return filepath.Join(home, ".local", "share", "onq")
}
