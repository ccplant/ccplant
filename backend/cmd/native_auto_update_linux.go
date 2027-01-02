package cmd

import (
	"fmt"
	"os"
	"path/filepath"
	"syscall"
)

// The timer runs as root. Never execute the legacy daemon-writable binary.
func prepareNativeUpdate(paths nativeInstallPaths) error {
	if _, err := os.Stat("/usr/bin/python3"); err != nil {
		return fmt.Errorf("native automatic updates require /usr/bin/python3 (or use --auto-update=false): %w", err)
	}
	base := nativeUpdateBase(paths)
	if err := os.MkdirAll(base, 0755); err != nil {
		return err
	}
	for dir := base; dir != "/"; dir = filepath.Dir(dir) {
		info, err := os.Lstat(dir)
		if err != nil {
			return err
		}
		if !info.IsDir() || info.Mode().Perm()&0022 != 0 || info.Sys().(*syscall.Stat_t).Uid != 0 {
			return fmt.Errorf("native update directory must be root owned and not writable by group or others: %s", dir)
		}
	}
	return nil
}
