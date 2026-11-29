// Package nativeexecution coordinates native agent startup with manager deletion.
package nativeexecution

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
)

// WithStartLock serializes the agent exec with the manager's durable
// termination write. The lock file lives in the session's private runtime.
func WithStartLock(root string, action func() error) error {
	lock, err := os.OpenFile(filepath.Join(root, "runtime", "agent-start.lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return err
	}
	defer func() { _ = lock.Close() }()
	for {
		err = syscall.Flock(int(lock.Fd()), syscall.LOCK_EX)
		if err != syscall.EINTR {
			break
		}
	}
	if err != nil {
		return err
	}
	return action()
}

// Start allows only an outstanding provision request to start a native agent.
func Start(root string, start func() error) error {
	return WithStartLock(root, func() error {
		data, err := os.ReadFile(filepath.Join(root, "runtime", "state.json"))
		if err != nil {
			return err
		}
		var state struct {
			Status string `json:"status"`
		}
		if err := json.Unmarshal(data, &state); err != nil {
			return err
		}
		switch state.Status {
		case "creating", "starting", "provisioning":
			return start()
		default:
			return fmt.Errorf("native agent start denied in session state %q", state.Status)
		}
	})
}
