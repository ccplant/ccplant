package sessionsettings

import "testing"

func TestSandboxPolicyFingerprintWireContract(t *testing.T) {
	payload := SandboxPolicyPayload{
		Allowed: []string{"example.com"}, CountMode: true,
		CanaryDomain: SandboxCanaryDomain,
	}
	const want = "sha256:8aaafa2692bf8f153946b1e82049c8a60041925ecf2b4509620ccce26e3e48c7"
	if got := payload.Fingerprint(); got != want {
		t.Fatalf("fingerprint = %q, want %q", got, want)
	}
}

func TestNewSandboxPolicyPayloadAlwaysIncludesCanary(t *testing.T) {
	payload := NewSandboxPolicyPayload([]string{"example.com"}, nil, false)
	if payload.CanaryDomain != SandboxCanaryDomain {
		t.Fatalf("canary domain = %q", payload.CanaryDomain)
	}
}
