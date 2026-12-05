//go:build !darwin && !linux && !windows

package runtime

import "os"

const ownerRecordInspectionSupported = false

func openRecordForInspection(_ *os.Root, _ string) (*os.File, error) {
	return nil, os.ErrPermission
}
