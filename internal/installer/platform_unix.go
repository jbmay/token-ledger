//go:build !windows

package installer

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
)

// IsDoubleClickLaunch always returns false on non-Windows systems.
func IsDoubleClickLaunch() bool {
	return false
}

// DefaultInstallDir returns ~/.local/bin on Unix platforms.
func DefaultInstallDir() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".local", "bin"), nil
}

// BinaryName returns the collector executable filename for Unix platforms.
func BinaryName() string {
	return "token-ledger-collector"
}

// IsDirInUserPath checks whether dir appears in the current PATH environment variable.
func IsDirInUserPath(dir string) bool {
	return PathContainsDir(os.Getenv("PATH"), dir, false)
}

// AddDirToUserPath is a no-op on Unix (shells manage PATH via dotfiles or Nix).
func AddDirToUserPath(dir string) (bool, error) {
	return false, nil
}

// RemoveDirFromUserPath is a no-op on Unix.
func RemoveDirFromUserPath(dir string) (bool, error) {
	return false, nil
}

// RegisterUninstaller is a no-op on non-Windows platforms.
func RegisterUninstaller(version, installDir, binaryPath string) error {
	return nil
}

// UnregisterUninstaller is a no-op on non-Windows platforms.
func UnregisterUninstaller() error {
	return nil
}

// ScheduleSelfDelete removes binaryPath directly on Unix (unlinking an open binary is safe).
func ScheduleSelfDelete(binaryPath, installDir string) error {
	err := os.Remove(binaryPath)
	if os.IsNotExist(err) {
		return nil
	}
	return err
}

// OpenBrowser opens targetURL with the platform browser launcher.
func OpenBrowser(targetURL string) error {
	if runtime.GOOS == "darwin" {
		return exec.Command("open", targetURL).Start()
	}
	return exec.Command("xdg-open", targetURL).Start()
}
