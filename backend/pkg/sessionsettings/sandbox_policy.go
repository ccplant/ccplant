package sessionsettings

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net"
	"strings"
)

// SandboxCanaryDomain is passed to nfa at process startup, independently of
// every policy payload. The active policy must classify it normally.
const SandboxCanaryDomain = "network-sandbox-canary.invalid"

// SandboxPolicyPayload is the wire contract sent to nfa's control API.
type SandboxPolicyPayload struct {
	Allowed   []string `json:"allowed,omitempty"`
	Denied    []string `json:"denied,omitempty"`
	CountMode bool     `json:"count_mode,omitempty"`
}

// SandboxPolicyApplyResponse confirms the policy installed by nfa.
type SandboxPolicyApplyResponse struct {
	Fingerprint string `json:"fingerprint"`
}

func NewSandboxPolicyPayload(allowed, denied []string, countMode bool) SandboxPolicyPayload {
	return SandboxPolicyPayload{
		Allowed:   SandboxAllowedDomains(allowed, denied),
		Denied:    denied,
		CountMode: countMode,
	}
}

// Fingerprint duplicates nfa's deliberately small wire algorithm. Keeping the
// calculation on both sides makes dropped or altered fields detectable.
func (p SandboxPolicyPayload) Fingerprint() string {
	canonical, _ := json.Marshal(struct {
		Allowed   []string `json:"allowed"`
		Denied    []string `json:"denied"`
		CountMode bool     `json:"count_mode"`
	}{
		Allowed:   nonNilSandboxDomains(p.Allowed),
		Denied:    nonNilSandboxDomains(p.Denied),
		CountMode: p.CountMode,
	})
	sum := sha256.Sum256(canonical)
	return "sha256:" + hex.EncodeToString(sum[:])
}

// CanaryShouldBlock predicts the effective response for the startup-configured
// canary using the same allowlist/denylist precedence as nfa. Count mode never
// blocks traffic, even when the underlying classification is blocked.
func (p SandboxPolicyPayload) CanaryShouldBlock(domain string) bool {
	if p.CountMode {
		return false
	}
	if len(p.Allowed) > 0 {
		return !sandboxDomainListMatches(domain, p.Allowed, true)
	}
	if len(p.Denied) > 0 {
		return sandboxDomainListMatches(domain, p.Denied, false)
	}
	return true
}

func sandboxDomainListMatches(domain string, patterns []string, allowlist bool) bool {
	host := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(domain), "."))
	for _, rawPattern := range patterns {
		pattern := strings.TrimSpace(rawPattern)
		if allowlist {
			// The canary probes /. Only an unscoped host or a root path rule can match it.
			if hostPattern, suffix, scoped := strings.Cut(pattern, "/"); scoped {
				if suffix != "" {
					continue
				}
				pattern = hostPattern
			}
			if hostPattern, _, err := net.SplitHostPort(pattern); err == nil {
				pattern = hostPattern
			}
		}
		pattern = strings.ToLower(strings.TrimSuffix(strings.TrimSpace(pattern), "."))
		if strings.HasPrefix(pattern, "*.") {
			suffix := pattern[1:]
			if host == pattern[2:] || strings.HasSuffix(host, suffix) {
				return true
			}
			continue
		}
		if idx := strings.Index(pattern, "*."); idx > 0 {
			if strings.HasPrefix(host, pattern[:idx]) && strings.HasSuffix(host, pattern[idx+1:]) {
				return true
			}
			continue
		}
		if host == pattern {
			return true
		}
	}
	return false
}

func nonNilSandboxDomains(values []string) []string {
	if values == nil {
		return []string{}
	}
	return values
}
