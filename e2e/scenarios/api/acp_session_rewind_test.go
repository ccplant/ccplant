//go:build e2e

package api_test

import (
	_ "embed"
	"testing"
	"time"
)

//go:embed testdata/acp_session_rewind.cjs
var airSessionRewindFixture string

func TestACPAIRSessionRewind(t *testing.T) {
	runACPAgentFixture(t, airSessionRewindFixture, 45*time.Second)
}
