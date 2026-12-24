package executorproxy

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"time"
)

const (
	FrameStdin byte = iota
	FrameStdinEOF
	FrameSignal
	FrameStdout
	FrameStderr
	FrameExit
)

const ActionCancelAll = "cancel_all"

type Request struct {
	Action string        `json:"action,omitempty"`
	Args   []string      `json:"args"`
	Cwd    string        `json:"cwd"`
	Env    []string      `json:"env"`
	Files  []ManagedFile `json:"files,omitempty"`
}

// CancelAll asks the executor server to terminate every command it currently
// owns. A Session Pod has one executor server and one ACP session, so this is
// the execution-plane fence for session/cancel.
func CancelAll(ctx context.Context, socket string) error {
	dialer := net.Dialer{}
	conn, err := dialer.DialContext(ctx, "unix", socket)
	if err != nil {
		return fmt.Errorf("connect executor cancellation socket: %w", err)
	}
	defer func() { _ = conn.Close() }()
	deadline := time.Now().Add(3 * time.Second)
	if ctxDeadline, ok := ctx.Deadline(); ok && ctxDeadline.Before(deadline) {
		deadline = ctxDeadline
	}
	if err := conn.SetDeadline(deadline); err != nil {
		return err
	}
	if err := WriteJSON(conn, Request{Action: ActionCancelAll}); err != nil {
		return fmt.Errorf("request executor cancellation: %w", err)
	}
	for {
		kind, data, err := ReadFrame(conn)
		if err != nil {
			return fmt.Errorf("wait for executor cancellation: %w", err)
		}
		if kind != FrameExit {
			continue
		}
		var exit Exit
		if err := json.Unmarshal(data, &exit); err != nil {
			return fmt.Errorf("decode executor cancellation: %w", err)
		}
		if exit.Error != "" || exit.Code != 0 {
			return fmt.Errorf("executor cancellation failed: code=%d error=%s", exit.Code, exit.Error)
		}
		return nil
	}
}

// ManagedFile is a point-in-time copy of a session-managed file. The executor
// client reads these from the agent filesystem for every shell invocation so
// stock Pods can expose profile files at the same paths in both containers.
type ManagedFile struct {
	Path   string `json:"path"`
	Data   []byte `json:"data,omitempty"`
	Mode   uint32 `json:"mode,omitempty"`
	Absent bool   `json:"absent,omitempty"`
}

type Exit struct {
	Code   int    `json:"code"`
	Signal string `json:"signal,omitempty"`
	Error  string `json:"error,omitempty"`
}

func WriteJSON(w io.Writer, value any) error {
	data, err := json.Marshal(value)
	if err != nil {
		return err
	}
	return WriteFrame(w, FrameStdin, data)
}

func ReadJSON(r io.Reader, value any) error {
	kind, data, err := ReadFrame(r)
	if err != nil {
		return err
	}
	if kind != FrameStdin {
		return fmt.Errorf("unexpected request frame %d", kind)
	}
	return json.Unmarshal(data, value)
}

func WriteFrame(w io.Writer, kind byte, data []byte) error {
	header := [5]byte{kind}
	binary.BigEndian.PutUint32(header[1:], uint32(len(data)))
	if _, err := w.Write(header[:]); err != nil {
		return err
	}
	_, err := w.Write(data)
	return err
}

func ReadFrame(r io.Reader) (byte, []byte, error) {
	var header [5]byte
	if _, err := io.ReadFull(r, header[:]); err != nil {
		return 0, nil, err
	}
	length := binary.BigEndian.Uint32(header[1:])
	if length > 16<<20 {
		return 0, nil, fmt.Errorf("executor frame too large: %d", length)
	}
	data := make([]byte, length)
	_, err := io.ReadFull(r, data)
	return header[0], data, err
}
