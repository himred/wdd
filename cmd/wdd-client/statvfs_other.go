//go:build !linux

package main

import (
	"errors"

	"github.com/pkg/sftp"
)

func statvfs(dir string) (*sftp.StatVFS, error) {
	return nil, errors.New("free space not available on this system")
}
