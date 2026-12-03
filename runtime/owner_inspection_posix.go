//go:build darwin || linux

package runtime

import (
	"os"
	"syscall"
)

const ownerRecordInspectionSupported = true

func openRecordForInspection(root *os.Root, name string) (*os.File, error) {
	return root.OpenFile(name, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
}
