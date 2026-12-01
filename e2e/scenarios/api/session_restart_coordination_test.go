//go:build e2e

package api_test

import "testing"

// TestSessionRestartCoordination is the XSM-08 live composition contract.
// Each subtest owns and cleans its fixtures so a stale resource from one
// boundary cannot satisfy another boundary's observation.
func TestSessionRestartCoordination(t *testing.T) {
	t.Run("checkpoint-settings-owner-revision", TestSessionRestartStateMachine)
	t.Run("suspend-resume-delete-terminal", TestSessionLifecycleStateMachine)
	t.Run("request-generation-owner-stale-completion", TestProvisionRequestStateMachine)
	t.Run("runtime-restart-id-readiness-exit", TestProvisionerServerStateMachine)
}
