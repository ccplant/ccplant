package nativeisolation

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
)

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

// The operator reserves a pool outside account, DynamicUser, and subordinate
// ranges. Reject local account collisions and processes already using it.
func (p Policy) checkIDs() error {
	overlaps := func(lo, n int) bool { return lo < p.FirstUID+p.Slots && lo+n > p.FirstUID }
	if overlaps(65534, 1) || overlaps(61184, 4096) {
		return errors.New("pool overlaps overflow or dynamic IDs")
	}
	for _, file := range []string{"/etc/passwd", "/etc/group", "/etc/subuid", "/etc/subgid"} {
		b, err := os.ReadFile(file)
		sub := strings.HasPrefix(file, "/etc/sub")
		if sub && os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return err
		}
		for _, line := range strings.Split(string(b), "\n") {
			fields := strings.Split(line, ":")
			if len(fields) < 3 {
				continue
			}
			lo, err := strconv.Atoi(fields[2])
			count := 1
			if sub {
				count = lo
				lo, err = strconv.Atoi(fields[1])
			}
			if err != nil || count < 1 || overlaps(lo, count) {
				return fmt.Errorf("invalid or conflicting reserved range in %s", file)
			}
		}
	}
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return err
	}
	for _, e := range entries {
		if _, err := strconv.Atoi(e.Name()); err != nil {
			continue
		}
		b, err := os.ReadFile("/proc/" + e.Name() + "/status")
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return err
		}
		for _, line := range strings.Split(string(b), "\n") {
			if strings.HasPrefix(line, "Uid:") || strings.HasPrefix(line, "Gid:") || strings.HasPrefix(line, "Groups:") {
				for _, value := range strings.Fields(line)[1:] {
					v, err := strconv.Atoi(value)
					if err != nil || overlaps(v, 1) {
						return errors.New("reserved identity already active")
					}
				}
			}
		}
	}
	return nil
}
