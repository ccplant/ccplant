package nativeisolation

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
)

func Init() error {
	for fd := 3; fd <= 6; fd++ {
		syscall.CloseOnExec(fd)
	}
	if err := verifyDarwinStage(); err != nil {
		return err
	}
	root := os.Getenv("AGENTAPI_NATIVE_SESSION_ROOT")
	dir := filepath.Join(root, "runtime")
	agent := filepath.Join(dir, "agent.sock")
	provisioner := filepath.Join(dir, "provisioner.sock")
	binary := os.Getenv("CCPLANT_BINARY_PATH")
	ready := os.NewFile(5, "ready")
	gate := os.NewFile(6, "launch")
	control, err := fileConn(3)
	if err != nil {
		return err
	}
	defer func() { _ = control.Close() }()
	rt, err := fileConn(4)
	if err != nil {
		return err
	}
	defer func() { _ = rt.Close() }()
	client, err := channelClient(control)
	if err != nil {
		return err
	}
	listener, srv, err := listenControl(filepath.Join(dir, "control.sock"), client)
	if err != nil {
		return err
	}
	defer func() { _ = srv.Close() }()
	done := make(chan error, 3)
	go func() { done <- srv.Serve(listener) }()
	go func() { serveChannel(rt, runtimeBridge(agent)); done <- errors.New("runtime channel closed") }()
	cmd := exec.Command(binary, "agent-provisioner", "--isolated-launch", "--socket", provisioner, "--settings-file", "")
	cmd.ExtraFiles = []*os.File{gate}
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	err = cmd.Start()
	_ = gate.Close()
	if err != nil {
		return err
	}
	defer func() { _ = cmd.Process.Kill() }()
	go func() { done <- cmd.Wait() }()
	_, err = ready.WriteString("ready")
	_ = ready.Close()
	if err != nil {
		return err
	}
	return <-done
}
