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
	runACPAgentFixture(t, airSubagentsFixture, 45*time.Second)
}
