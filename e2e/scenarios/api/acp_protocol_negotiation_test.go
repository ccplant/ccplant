//go:build e2e

package api_test

import (
	_ "embed"
	"testing"
	"time"
)

//go:embed testdata/acp_protocol_negotiation.cjs
var acpProtocolNegotiationFixture string

func TestACPProtocolNegotiation(t *testing.T) {
	runACPAgentFixture(t, acpProtocolNegotiationFixture, 240*time.Second)
}
