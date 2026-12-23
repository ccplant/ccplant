package acp

// TerminalOutput is the structured terminal update attached to an ACP tool
// call. Data is the chunk for this event and Output is the bounded transcript
// on completion.
type TerminalOutput struct {
	ID        string  `json:"id"`
	Command   string  `json:"command,omitempty"`
	Cwd       string  `json:"cwd,omitempty"`
	Stream    string  `json:"stream,omitempty"`
	Data      string  `json:"data,omitempty"`
	Output    string  `json:"output,omitempty"`
	ExitCode  *int    `json:"exitCode,omitempty"`
	Signal    *string `json:"signal,omitempty"`
	Exited    bool    `json:"exited,omitempty"`
	Truncated bool    `json:"truncated,omitempty"`
}
