//go:build !linux

package dest

import "errors"

func diskSpace(dir string) (free, total int64, err error) {
	return 0, 0, errors.New("not known on this system")
}
