//go:build windows

package installer

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows/registry"
)

const (
	uninstallRegSubkey = `Software\Microsoft\Windows\CurrentVersion\Uninstall\TokenLedgerCollector`

	hwndBroadcast   = 0xFFFF
	wmSettingChange = 0x001A
	smtoAbortIfHung = 0x0002

	winCreateNewProcessGroup = 0x00000200
	winDetachedProcess       = 0x00000008
	winCreateNoWindow        = 0x08000000
)

var (
	kernel32DLL             = syscall.NewLazyDLL("kernel32.dll")
	user32DLL               = syscall.NewLazyDLL("user32.dll")
	procGetConsoleProcList  = kernel32DLL.NewProc("GetConsoleProcessList")
	procSendMessageTimeoutW = user32DLL.NewProc("SendMessageTimeoutW")
)

// IsDoubleClickLaunch reports whether the executable was launched in its own
// transient console window (typical of double-clicking in File Explorer).
func IsDoubleClickLaunch() bool {
	var pids [4]uint32
	n, _, _ := procGetConsoleProcList.Call(
		uintptr(unsafe.Pointer(&pids[0])),
		uintptr(len(pids)),
	)
	return n <= 1
}

// DefaultInstallDir returns the per-user Windows binary directory (%LOCALAPPDATA%\Programs\token-ledger).
func DefaultInstallDir() (string, error) {
	if base := strings.TrimSpace(os.Getenv("LOCALAPPDATA")); base != "" {
		return filepath.Join(base, "Programs", "token-ledger"), nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, "AppData", "Local", "Programs", "token-ledger"), nil
}

// BinaryName returns the installed collector executable filename for Windows.
func BinaryName() string {
	return "token-ledger-collector.exe"
}

// IsDirInUserPath checks whether dir is present in HKCU\Environment\Path.
func IsDirInUserPath(dir string) bool {
	k, err := registry.OpenKey(registry.CURRENT_USER, "Environment", registry.QUERY_VALUE)
	if err != nil {
		return PathContainsDir(os.Getenv("PATH"), dir, true)
	}
	defer func() { _ = k.Close() }()
	cur, _, err := k.GetStringValue("Path")
	if err != nil {
		return PathContainsDir(os.Getenv("PATH"), dir, true)
	}
	return PathContainsDir(cur, dir, true)
}

// AddDirToUserPath prepends dir to HKCU\Environment\Path if missing and broadcasts WM_SETTINGCHANGE.
func AddDirToUserPath(dir string) (bool, error) {
	k, _, err := registry.CreateKey(registry.CURRENT_USER, "Environment", registry.QUERY_VALUE|registry.SET_VALUE)
	if err != nil {
		return false, fmt.Errorf("open HKCU\\Environment: %w", err)
	}
	defer func() { _ = k.Close() }()

	cur, valType, err := k.GetStringValue("Path")
	if err == registry.ErrNotExist {
		cur = ""
		valType = registry.EXPAND_SZ
	} else if err != nil {
		return false, fmt.Errorf("read HKCU\\Environment\\Path: %w", err)
	}

	updated, changed := UpdatePathList(cur, dir, ';', true, true)
	if !changed {
		return false, nil
	}

	if valType == registry.EXPAND_SZ || strings.Contains(updated, "%") {
		err = k.SetExpandStringValue("Path", updated)
	} else {
		err = k.SetStringValue("Path", updated)
	}
	if err != nil {
		return false, fmt.Errorf("write HKCU\\Environment\\Path: %w", err)
	}

	broadcastEnvironmentChange()
	return true, nil
}

// RemoveDirFromUserPath removes dir from HKCU\Environment\Path and broadcasts WM_SETTINGCHANGE.
func RemoveDirFromUserPath(dir string) (bool, error) {
	k, err := registry.OpenKey(registry.CURRENT_USER, "Environment", registry.QUERY_VALUE|registry.SET_VALUE)
	if err == registry.ErrNotExist {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("open HKCU\\Environment: %w", err)
	}
	defer func() { _ = k.Close() }()

	cur, valType, err := k.GetStringValue("Path")
	if err == registry.ErrNotExist {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("read HKCU\\Environment\\Path: %w", err)
	}

	updated, changed := UpdatePathList(cur, dir, ';', true, false)
	if !changed {
		return false, nil
	}

	if valType == registry.EXPAND_SZ || strings.Contains(updated, "%") {
		err = k.SetExpandStringValue("Path", updated)
	} else {
		err = k.SetStringValue("Path", updated)
	}
	if err != nil {
		return false, fmt.Errorf("write HKCU\\Environment\\Path: %w", err)
	}

	broadcastEnvironmentChange()
	return true, nil
}

func broadcastEnvironmentChange() {
	envPtr, err := syscall.UTF16PtrFromString("Environment")
	if err != nil {
		return
	}
	var res uintptr
	_, _, _ = procSendMessageTimeoutW.Call(
		hwndBroadcast,
		wmSettingChange,
		0,
		uintptr(unsafe.Pointer(envPtr)),
		smtoAbortIfHung,
		5000,
		uintptr(unsafe.Pointer(&res)),
	)
}

// RegisterUninstaller adds a per-user Windows Installed Apps / Programs entry.
func RegisterUninstaller(version, installDir, binaryPath string) error {
	k, _, err := registry.CreateKey(registry.CURRENT_USER, uninstallRegSubkey, registry.SET_VALUE)
	if err != nil {
		return fmt.Errorf("create uninstall registry key: %w", err)
	}
	defer func() { _ = k.Close() }()

	ver := strings.TrimSpace(version)
	if ver == "" {
		ver = "0.1.0"
	}

	sizeKB := uint32(1)
	if info, err := os.Stat(binaryPath); err == nil && info.Size() > 0 {
		kb := uint32((info.Size() + 1023) / 1024)
		if kb > 0 {
			sizeKB = kb
		}
	}

	stringsToSet := map[string]string{
		"DisplayName":          "Token Ledger Collector (Antigravity Plugin)",
		"DisplayVersion":       ver,
		"Publisher":            "Token Ledger",
		"InstallLocation":      installDir,
		"DisplayIcon":          binaryPath + ",0",
		"UninstallString":      fmt.Sprintf("\"%s\" setup --uninstall", binaryPath),
		"QuietUninstallString": fmt.Sprintf("\"%s\" uninstall --yes", binaryPath),
		"ModifyPath":           fmt.Sprintf("\"%s\" setup", binaryPath),
		"URLInfoAbout":         "https://github.com/jbmay/token-ledger",
	}
	for name, val := range stringsToSet {
		if err := k.SetStringValue(name, val); err != nil {
			return fmt.Errorf("write uninstall value %s: %w", name, err)
		}
	}
	if err := k.SetDWordValue("NoModify", 0); err != nil {
		return err
	}
	if err := k.SetDWordValue("NoRepair", 0); err != nil {
		return err
	}
	return k.SetDWordValue("EstimatedSize", sizeKB)
}

// UnregisterUninstaller removes the per-user Windows Installed Apps entry.
func UnregisterUninstaller() error {
	err := registry.DeleteKey(registry.CURRENT_USER, uninstallRegSubkey)
	if err == registry.ErrNotExist {
		return nil
	}
	return err
}

// ScheduleSelfDelete spawns a hidden delayed cmd.exe cleanup process so the running
// installed collector executable can delete itself right after exiting.
func ScheduleSelfDelete(binaryPath, installDir string) error {
	for _, s := range []string{binaryPath, installDir} {
		if strings.ContainsAny(s, "\"\r\n\x00") {
			return fmt.Errorf("unsafe path character in %q", s)
		}
	}
	cmdLine := fmt.Sprintf("cmd.exe /c \"ping -n 4 127.0.0.1 >nul & del /f /q \"%s\" & rmdir \"%s\"\"", binaryPath, installDir)
	cmd := exec.Command("cmd.exe")
	cmd.SysProcAttr = &syscall.SysProcAttr{
		CmdLine:       cmdLine,
		HideWindow:    true,
		CreationFlags: winCreateNewProcessGroup | winDetachedProcess | winCreateNoWindow,
	}
	cmd.Stdin = nil
	cmd.Stdout = nil
	cmd.Stderr = nil
	return cmd.Start()
}

// OpenBrowser launches targetURL in the user's default Windows browser.
func OpenBrowser(targetURL string) error {
	return exec.Command("rundll32", "url.dll,FileProtocolHandler", targetURL).Start()
}
