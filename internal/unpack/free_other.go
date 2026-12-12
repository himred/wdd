//go:build !linux

package unpack

import "errors"

func freeSpace(dir string) (int64, error) {
	return 0, errors.New("free space not available on this system")
}
