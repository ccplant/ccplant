//go:build linux || darwin

package nativeisolation

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"syscall"
)

type Policy struct {
	Directory, Cgroup, Binary, Tools string
	Manager, FirstUID, Slots         int
}

type request struct{ Runner, Token string }

var identifier = regexp.MustCompile("^[a-zA-Z0-9_-]{1,96}$")

func trustedPath(path string) error {
	if !filepath.IsAbs(path) || path != filepath.Clean(path) {
		return fmt.Errorf("require clean absolute path %q", path)
	}
	for {
		fi, err := os.Lstat(path)
		if err != nil {
			return err
		}
		if fi.Sys().(*syscall.Stat_t).Uid != 0 || fi.Mode()&0022 != 0 || fi.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("unsafe helper path %s", path)
		}
		if path == "/" {
			return nil
		}
		path = filepath.Dir(path)
	}
}
