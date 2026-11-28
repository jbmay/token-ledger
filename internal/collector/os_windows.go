//go:build windows

package collector

import (
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"unsafe"
)

const (
	winCreateNewProcessGroup = 0x00000200
	winDetachedProcess       = 0x00000008
	winCreateNoWindow        = 0x08000000

	lockfileExclusiveLock = 0x00000002
)

var (
	kernel32DLL      = syscall.NewLazyDLL("kernel32.dll")
	procLockFileEx   = kernel32DLL.NewProc("LockFileEx")
	procUnlockFileEx = kernel32DLL.NewProc("UnlockFileEx")
)

func configureDetachedProcess(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{
		HideWindow:    true,
		CreationFlags: winCreateNewProcessGroup | winDetachedProcess | winCreateNoWindow,
	}
}

func checkConfigPermissions(path string, st os.FileInfo) string {
	// Windows Go FileInfo.Mode().Perm() synthesizes POSIX bits (e.g. 0666) from
	// the read-only attribute rather than reflecting NTFS ACLs.
	return ""
}

func acquireLock(stateDir string) (func(), error) {
	if err := os.MkdirAll(stateDir, 0o700); err != nil {
		return nil, err
	}
	lockPath := filepath.Join(stateDir, "sync.lock")
	f, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	var ol syscall.Overlapped
	r1, _, callErr := procLockFileEx.Call(
		uintptr(f.Fd()),
		uintptr(lockfileExclusiveLock),
		0,
		1,
		0,
		uintptr(unsafe.Pointer(&ol)),
	)
	if r1 == 0 {
		_ = f.Close()
		return nil, callErr
	}
	return func() {
		var releaseOL syscall.Overlapped
		_, _, _ = procUnlockFileEx.Call(
			uintptr(f.Fd()),
			0,
			1,
			0,
			uintptr(unsafe.Pointer(&releaseOL)),
		)
		_ = f.Close()
	}, nil
}
