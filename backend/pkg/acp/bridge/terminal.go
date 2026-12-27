package bridge

import (
	"encoding/json"
	"strings"

	"github.com/takutakahashi/agentapi-proxy/pkg/acp"
	"github.com/takutakahashi/agentapi-proxy/pkg/acp/internal/terminaltext"
)

const maxTerminalOutput = terminaltext.MaxOutputBytes

type terminalReport struct {
	ID       string  `json:"terminal_id"`
	Command  string  `json:"command"`
	Cwd      string  `json:"cwd"`
	Stream   string  `json:"stream"`
	Data     string  `json:"data"`
	ExitCode *int    `json:"exit_code"`
	Signal   *string `json:"signal"`
}

type terminalMetadata struct {
	Info   *terminalReport
	Output *terminalReport
	Delta  *terminalReport
	Exit   *terminalReport
}

func takeTerminalMetadata(update *acp.SessionUpdate) terminalMetadata {
	var raw map[string]json.RawMessage
	if json.Unmarshal(update.Meta, &raw) != nil {
		return terminalMetadata{}
	}
	var metadata terminalMetadata
	for key, target := range map[string]**terminalReport{
		"terminal_info": &metadata.Info, "terminal_output": &metadata.Output,
		"terminal_output_delta": &metadata.Delta, "terminal_exit": &metadata.Exit,
	} {
		if value, ok := raw[key]; ok {
			var report terminalReport
			if json.Unmarshal(value, &report) == nil && report.ID != "" && len(report.ID) <= 256 {
				*target = &report
			}
			delete(raw, key)
		}
	}
	// Terminal input is neither output nor part of the transcript.
	delete(raw, "terminal_input")
	update.Meta = nil
	if len(raw) > 0 {
		update.Meta, _ = json.Marshal(raw)
	}
	return metadata
}

type terminalState struct {
	id        string
	command   string
	cwd       string
	exitCode  *int
	signal    *string
	exited    bool
	truncated bool
	output    strings.Builder
	escape    terminaltext.Sanitizer
}

func (state *terminalState) apply(update *acp.SessionUpdate, metadata terminalMetadata, finished bool) {
	var input struct {
		Command string
		Cwd     string
	}
	if update.RawInput != nil {
		raw, _ := json.Marshal(update.RawInput)
		_ = json.Unmarshal(raw, &input)
	}
	if info := metadata.Info; info != nil && info.ID == state.id {
		if info.Command != "" {
			input.Command = info.Command
		}
		if info.Cwd != "" {
			input.Cwd = info.Cwd
		}
	}
	if input.Command != "" {
		state.command = terminaltext.CleanLabel(input.Command)
	}
	if input.Cwd != "" {
		state.cwd = terminaltext.CleanLabel(input.Cwd)
	}

	event := acp.TerminalOutput{ID: state.id, Command: state.command, Cwd: state.cwd}
	chunk := metadata.Delta
	if chunk == nil {
		chunk = metadata.Output
	}
	if chunk != nil && chunk.ID == state.id && !state.exited {
		switch chunk.Stream {
		case "stdout", "stderr", "combined":
			event.Stream = chunk.Stream
		}
		event.Data, event.Truncated = state.escape.Clean(chunk.Data, maxTerminalOutput-state.output.Len())
		state.truncated = state.truncated || event.Truncated
		state.output.WriteString(event.Data)
	}
	if exit := metadata.Exit; exit != nil && exit.ID == state.id && !state.exited {
		state.exited = true
		state.exitCode = exit.ExitCode
		if exit.Signal != nil {
			signal := terminaltext.CleanLabel(*exit.Signal)
			state.signal = &signal
		}
	}
	event.Exited, event.ExitCode, event.Signal = state.exited, state.exitCode, state.signal
	event.Truncated = state.truncated
	if finished {
		event.Output = state.output.String()
	}
	update.Terminal = &event
}
