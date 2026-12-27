//go:build e2e

package api_test

import (
	_ "embed"
	"testing"
	"time"
)

//go:embed testdata/acp_pi_v1.cjs
var acpPiV1Fixture string

func TestACPPiV1(t *testing.T) {
	runACPAgentFixture(t, acpPiV1Fixture, 240*time.Second)
}
