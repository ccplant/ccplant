package bridge

import (
	"encoding/json"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/takutakahashi/agentapi-proxy/pkg/acp"
)

const maxTerminalOutput = 64 * 1024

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
	escape    escapeState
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
		state.command = cleanTerminalLabel(input.Command)
	}
	if input.Cwd != "" {
		state.cwd = cleanTerminalLabel(input.Cwd)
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
		event.Data, event.Truncated = state.escape.clean(chunk.Data, maxTerminalOutput-state.output.Len())
		state.truncated = state.truncated || event.Truncated
		state.output.WriteString(event.Data)
	}
	if exit := metadata.Exit; exit != nil && exit.ID == state.id && !state.exited {
		state.exited = true
		state.exitCode = exit.ExitCode
		if exit.Signal != nil {
			signal := cleanTerminalLabel(*exit.Signal)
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

func cleanTerminalLabel(value string) string {
	var escape escapeState
	clean, _ := escape.clean(value, 4096)
	return clean
}

type escapeState uint8

const (
	terminalText escapeState = iota
	terminalEscape
	terminalIntermediate
	terminalCSI
	terminalString
	terminalStringEscape
)

// Escape state survives chunk boundaries, including OSC hyperlinks and
// sequences split immediately after ESC.
func (state *escapeState) clean(input string, budget int) (string, bool) {
	var result strings.Builder
	for _, r := range input {
		switch *state {
		case terminalText:
			switch r {
			case 0x1b:
				*state = terminalEscape
			case 0x9b:
				*state = terminalCSI
			case 0x90, 0x98, 0x9d, 0x9e, 0x9f:
				*state = terminalString
			default:
				if !unicode.IsControl(r) || r == '\n' || r == '\t' {
					if result.Len()+utf8.RuneLen(r) > budget {
						return result.String(), true
					}
					result.WriteRune(r)
				}
			}
		case terminalEscape:
			switch {
			case r == '[':
				*state = terminalCSI
			case r == ']' || r == 'P' || r == 'X' || r == '^' || r == '_':
				*state = terminalString
			case r >= 0x20 && r <= 0x2f:
				*state = terminalIntermediate
			default:
				*state = terminalText
			}
		case terminalCSI:
			if r >= 0x40 && r <= 0x7e {
				*state = terminalText
			}
		case terminalIntermediate:
			if r >= 0x30 {
				*state = terminalText
			}
		case terminalString:
			switch r {
			case 0x07, 0x9c:
				*state = terminalText
			case 0x1b:
				*state = terminalStringEscape
			}
		case terminalStringEscape:
			if r == '\\' {
				*state = terminalText
			} else {
				*state = terminalString
			}
		}
	}
	return result.String(), false
}
