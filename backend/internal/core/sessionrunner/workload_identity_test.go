package sessionrunner

import "testing"

func TestWorkloadIdentityPolicyUsesOnlyAuthorizedScope(t *testing.T) {
	policy := WorkloadIdentityPolicy{AllowedUsers: []string{"alice"}, AllowedTeams: []string{"analytics"}}
	tests := []struct {
		name    string
		subject WorkloadIdentitySubject
		allowed bool
	}{
		{"allowed user", WorkloadIdentitySubject{"data", SubjectUser, "alice", "", ""}, true},
		{"team profile for personal session", WorkloadIdentitySubject{"data", SubjectUser, "bob", "", "analytics"}, true},
		{"resource team must be allowed", WorkloadIdentitySubject{"data", SubjectUser, "alice", "", "other"}, false},
		{"allowed team", WorkloadIdentitySubject{"data", SubjectTeam, "bob", "analytics", ""}, true},
		{"user cannot use team allowance", WorkloadIdentitySubject{"data", SubjectUser, "bob", "analytics", ""}, false},
		{"team cannot use user allowance", WorkloadIdentitySubject{"data", SubjectTeam, "alice", "other", ""}, false},
		{"team requires authenticated user", WorkloadIdentitySubject{"data", SubjectTeam, "", "analytics", ""}, false},
		{"scope required", WorkloadIdentitySubject{"data", "", "alice", "", ""}, false},
		{"profile required", WorkloadIdentitySubject{"", SubjectUser, "alice", "", ""}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := policy.Allows(tt.subject); got != tt.allowed {
				t.Fatalf("allowed = %v, want %v", got, tt.allowed)
			}
		})
	}
}
