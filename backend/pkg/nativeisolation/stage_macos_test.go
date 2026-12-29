//go:build linux || darwin

package nativeisolation

import (
	"os"
	"slices"
	"testing"
)

func TestDarwinStageCommand(t *testing.T) {
	t.Setenv("PROVISIONER_TOKEN", "secret")
	root := "/private/var/test/native-10000/work"
	cmd, err := darwinStageCommand(root, "/opt/native/ccplant", "/opt/tools", 10000, "runner")
	if err != nil {
		t.Fatal(err)
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if cmd.Process != nil || cmd.Path != self || cmd.Dir != root+"/workdir" || !slices.Equal(cmd.Env, []string{"PATH=/usr/bin:/bin"}) || !slices.Equal(cmd.Args, []string{self, "stage", root, "/opt/native/ccplant", "/opt/tools", "10000", "runner"}) {
		t.Fatal("unexpected stage command")
	}
	c := cmd.SysProcAttr.Credential
	if c == nil || c.Uid != 10000 || c.Gid != 10000 || c.NoSetGroups || len(c.Groups) != 0 {
		t.Fatal("unexpected stage credentials")
	}
}
