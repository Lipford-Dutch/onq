// Package winutil provides shared Windows file and process operations.
package winutil

import (
	"os"

	"golang.org/x/sys/windows"
)

// Lock a byte beyond the PID text so a competing serve can still read it.
func Lock(path string, wait bool) (*os.File, error) {
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return nil, err
	}
	flags := uint32(windows.LOCKFILE_EXCLUSIVE_LOCK)
	if !wait {
		flags |= windows.LOCKFILE_FAIL_IMMEDIATELY
	}
	if err = windows.LockFileEx(windows.Handle(f.Fd()), flags, 0, 1, 0, &windows.Overlapped{Offset: 64}); err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}

func LockSibling(path string) (func(), error) {
	f, err := Lock(path+".lock", true)
	if err != nil {
		return nil, err
	}
	return func() { f.Close() }, nil
}

func FileID(path string) any {
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer f.Close()
	var info windows.ByHandleFileInformation
	if windows.GetFileInformationByHandle(windows.Handle(f.Fd()), &info) != nil {
		return nil
	}
	return [3]uint32{info.VolumeSerialNumber, info.FileIndexHigh, info.FileIndexLow}
}
