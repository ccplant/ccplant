//go:build e2e

package api_test

import (
	_ "embed"
	"testing"
	"time"
)

//go:embed testdata/acp_v2_subagents.cjs
var v2SubagentsFixture string

func TestACPV2Subagents(t *testing.T) {
	runACPAgentFixture(t, v2SubagentsFixture, 45*time.Second)
}
