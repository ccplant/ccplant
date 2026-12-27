//go:build e2e

package api_test

import (
	_ "embed"
	"testing"
	"time"
)

//go:embed testdata/acp_v2_background_work.cjs
var acpV2BackgroundWorkFixture string

func TestACPV2BackgroundWork(t *testing.T) {
	runACPAgentFixture(t, acpV2BackgroundWorkFixture, 60*time.Second)
}
