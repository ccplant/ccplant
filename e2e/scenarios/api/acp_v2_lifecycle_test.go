//go:build e2e

package api_test

import (
	_ "embed"
	"testing"
	"time"
)

//go:embed testdata/acp_v2_lifecycle.cjs
var acpV2LifecycleFixture string

func TestACPV2Lifecycle(t *testing.T) {
	runACPAgentFixture(t, acpV2LifecycleFixture, 60*time.Second)
}
