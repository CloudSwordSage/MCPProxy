//go:build windows

package diag

import (
	"fmt"
	"os"

	"golang.org/x/sys/windows"
)

func redirectStderr(file *os.File) error {
	os.Stderr = file
	if err := windows.SetStdHandle(windows.STD_ERROR_HANDLE, windows.Handle(file.Fd())); err != nil {
		return fmt.Errorf("redirect STD_ERROR_HANDLE: %w", err)
	}
	return nil
}
