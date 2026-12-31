//go:build !windows

package diag

import "os"

func redirectStderr(file *os.File) error {
	os.Stderr = file
	return nil
}
