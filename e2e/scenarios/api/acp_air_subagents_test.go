//go:build e2e

package api_test

import (
	_ "embed"
	"testing"
	"time"
)

//go:embed testdata/acp_air_subagents.cjs
var airSubagentsFixture string

func TestACPAIRNativeSubagents(t *testing.T) {
	runAIRSubagentFixture(t, "main")
}

func TestClaudeAIRBackgroundSubagents(t *testing.T) {
	runAIRSubagentFixture(t, "backgroundMain")
}

func runAIRSubagentFixture(t *testing.T, entrypoint string) {
	t.Helper()
	runACPAgentFixture(t, airSubagentsFixture+"\n"+entrypoint+"().catch(error => { console.error(error); process.exitCode = 1; });\n", 45*time.Second)
}
