package sessionsettings

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestSandboxPolicyFingerprintWireContract(t *testing.T) {
	payload := SandboxPolicyPayload{
		Allowed: []string{"example.com"}, CountMode: true,
	}
	const want = "sha256:5f4c90061680729e96aa7acb7122c385fa20fc54b03a35d166d87bfa9ad45b4c"
	if got := payload.Fingerprint(); got != want {
		t.Fatalf("fingerprint = %q, want %q", got, want)
	}
}

func TestNewSandboxPolicyPayloadDoesNotIncludeCanary(t *testing.T) {
	payload := NewSandboxPolicyPayload([]string{"example.com"}, nil, false)
	encoded, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(encoded), "canary") {
		t.Fatalf("policy payload contains canary metadata: %s", encoded)
	}
}

func TestSandboxPolicyCanaryExpectedOutcome(t *testing.T) {
	const canary = SandboxCanaryDomain
	for _, tc := range []struct {
		name    string
		payload SandboxPolicyPayload
		blocked bool
	}{
		{name: "empty policy denies all", payload: SandboxPolicyPayload{}, blocked: true},
		{name: "allowlist misses canary", payload: SandboxPolicyPayload{Allowed: []string{"example.com"}}, blocked: true},
		{name: "allowlist wildcard includes canary", payload: SandboxPolicyPayload{Allowed: []string{"*.invalid"}}, blocked: false},
		{name: "path rule excludes canary root", payload: SandboxPolicyPayload{Allowed: []string{canary + "/API"}}, blocked: true},
		{name: "root path rule includes canary root", payload: SandboxPolicyPayload{Allowed: []string{"*.invalid.:80/"}}, blocked: false},
		{name: "denylist misses canary", payload: SandboxPolicyPayload{Denied: []string{"bad.example"}}, blocked: false},
		{name: "denylist includes canary", payload: SandboxPolicyPayload{Denied: []string{canary}}, blocked: true},
		{name: "count mode passes blocked canary", payload: SandboxPolicyPayload{Allowed: []string{"example.com"}, CountMode: true}, blocked: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.payload.CanaryShouldBlock(canary); got != tc.blocked {
				t.Fatalf("CanaryShouldBlock() = %t, want %t", got, tc.blocked)
			}
		})
	}
}
