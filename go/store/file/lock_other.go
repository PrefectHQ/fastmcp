//go:build !darwin && !dragonfly && !freebsd && !linux && !netbsd && !openbsd && !solaris && !windows

package file

import (
	"errors"
	"os"
)

var errLockBusy = errors.New("store/file: lock busy")

func tryLock(*os.File) error { return errors.ErrUnsupported }
