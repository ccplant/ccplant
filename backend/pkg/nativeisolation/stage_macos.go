//go:build linux || darwin

package nativeisolation

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"syscall"
)

// Construction only. Linux builds exercise the credential and environment
// contract without launching a privileged helper.
func darwinStageCommand(root, binary, tools string, uid int, runner string) (*exec.Cmd, error) {
	args := []string{root, binary, tools, strconv.Itoa(uid), runner}
	if _, err := parseMacStage(args); err != nil {
		return nil, err
	}
	self, err := os.Executable()
	if err != nil {
		return nil, err
	}
	if !filepath.IsAbs(self) {
		return nil, errors.New("invalid helper executable")
	}
	cmd := exec.Command(self, append([]string{"stage"}, args...)...)
	cmd.Dir = root + "/workdir"
	cmd.Env = []string{"PATH=/usr/bin:/bin"}
	// Keep NoSetGroups false. The child must clear the helper's groups.
	cmd.SysProcAttr = &syscall.SysProcAttr{Credential: &syscall.Credential{Uid: uint32(uid), Gid: uint32(uid)}}
	return cmd, nil
}
