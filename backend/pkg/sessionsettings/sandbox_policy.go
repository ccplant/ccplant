package sessionsettings

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
)

// SandboxCanaryDomain is reserved by nfa for an in-Pod policy-path probe.
const SandboxCanaryDomain = "network-sandbox-canary.invalid"

// SandboxPolicyPayload is the wire contract sent to nfa's control API.
type SandboxPolicyPayload struct {
	Allowed      []string `json:"allowed,omitempty"`
	Denied       []string `json:"denied,omitempty"`
	CountMode    bool     `json:"count_mode,omitempty"`
	CanaryDomain string   `json:"canary_domain,omitempty"`
}

// SandboxPolicyApplyResponse confirms the policy installed by nfa.
type SandboxPolicyApplyResponse struct {
	Fingerprint  string `json:"fingerprint"`
	CanaryDomain string `json:"canary_domain"`
}

func NewSandboxPolicyPayload(allowed, denied []string, countMode bool) SandboxPolicyPayload {
	return SandboxPolicyPayload{
		Allowed:      SandboxAllowedDomains(allowed, denied),
		Denied:       denied,
		CountMode:    countMode,
		CanaryDomain: SandboxCanaryDomain,
	}
}

// Fingerprint duplicates nfa's deliberately small wire algorithm. Keeping the
// calculation on both sides makes dropped or altered fields detectable.
func (p SandboxPolicyPayload) Fingerprint() string {
	canonical, _ := json.Marshal(struct {
		Allowed      []string `json:"allowed"`
		Denied       []string `json:"denied"`
		CountMode    bool     `json:"count_mode"`
		CanaryDomain string   `json:"canary_domain"`
	}{
		Allowed:      nonNilSandboxDomains(p.Allowed),
		Denied:       nonNilSandboxDomains(p.Denied),
		CountMode:    p.CountMode,
		CanaryDomain: p.CanaryDomain,
	})
	sum := sha256.Sum256(canonical)
	return "sha256:" + hex.EncodeToString(sum[:])
}

func nonNilSandboxDomains(values []string) []string {
	if values == nil {
		return []string{}
	}
	return values
}
