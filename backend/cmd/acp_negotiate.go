package cmd

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"time"

	"github.com/takutakahashi/agentapi-proxy/internal/buildinfo"
	"github.com/takutakahashi/agentapi-proxy/pkg/acp"
	"github.com/takutakahashi/agentapi-proxy/pkg/acp/jsonrpc"
)

func negotiateACP(ctx context.Context, cwd string, args []string, profile acp.AgentProfile) (json.RawMessage, error) {
	return acp.NegotiateInitialize(ctx, profile, acp.AgentInfo{Name: "ccplant", Version: buildinfo.Version}, func(ctx context.Context, params any) (json.RawMessage, error) {
		ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		proc := exec.CommandContext(ctx, args[0], args[1:]...)
		proc.Dir = cwd
		proc.Stderr = os.Stderr
		stdin, err := proc.StdinPipe()
		if err != nil {
			return nil, err
		}
		defer stdin.Close() //nolint:errcheck
		stdout, err := proc.StdoutPipe()
		if err != nil {
			return nil, err
		}
		defer stdout.Close() //nolint:errcheck
		if err := proc.Start(); err != nil {
			return nil, fmt.Errorf("start ACP agent: %w", err)
		}
		defer func() {
			cancel()
			_ = proc.Wait()
		}()
		stop := context.AfterFunc(ctx, func() {
			_ = stdin.Close()
			_ = stdout.Close()
		})
		defer stop()

		payload, err := json.Marshal(params)
		if err != nil {
			return nil, err
		}
		id := json.RawMessage("1")
		if err := json.NewEncoder(stdin).Encode(jsonrpc.Message{
			JSONRPC: "2.0", ID: &id, Method: "initialize", Params: payload,
		}); err != nil {
			return nil, err
		}
		decoder := json.NewDecoder(stdout)
		for {
			var response jsonrpc.Message
			if err := decoder.Decode(&response); err != nil {
				if ctx.Err() != nil {
					return nil, ctx.Err()
				}
				return nil, fmt.Errorf("read initialize response: %w", err)
			}
			if response.JSONRPC == "2.0" && response.Method != "" && response.ID == nil &&
				response.Result == nil && response.Error == nil {
				continue
			}
			if response.JSONRPC != "2.0" || response.Method != "" || response.ID == nil ||
				string(*response.ID) != string(id) || (response.Result == nil) == (response.Error == nil) {
				return nil, fmt.Errorf("invalid ACP initialize response envelope")
			}
			if response.Error != nil {
				return nil, response.Error
			}
			return response.Result, nil
		}
	})
}
