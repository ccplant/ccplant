//go:build e2e

package api_test

import "testing"

// TestProvisioningLifecycleCoordination is the XSM-04 preview contract. The
// subtests deliberately retain their own fixtures and cleanup so a failure at
// one boundary cannot make a later boundary look successful.
func TestProvisioningLifecycleCoordination(t *testing.T) {
	t.Run("session-suspend-resume-terminal", TestSessionLifecycleStateMachine)
	t.Run("request-owner-generation-replacement", TestProvisionRequestStateMachine)
	t.Run("provisioner-restart-ready-exit-retry", TestProvisionerServerStateMachine)
	t.Run("restart-owner-checkpoint-ready", TestSessionRestartStateMachine)
}
