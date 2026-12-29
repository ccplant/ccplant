//go:build e2e && !darwin

package api_test

import "testing"

// Keep the scenario discoverable by the Linux catalog checker.
func TestNativeIsolationDarwin(t *testing.T) {
	t.Fatal("requires a disposable macOS host")
}
