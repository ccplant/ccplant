package sessionrunner

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"slices"
)

const WorkloadIdentityTag = "wif"

// WorkloadIdentitySubject is populated from the parent API's authorized start
// context. The profile name is the only part selected by a session tag.
type WorkloadIdentitySubject struct {
	Profile        string      `json:"profile"`
	Scope          SubjectType `json:"scope"`
	UserID         string      `json:"user_id"`
	TeamID         string      `json:"team_id,omitempty"`
	ResourceTeamID string      `json:"resource_team_id,omitempty"`
}

type WorkloadIdentityPolicy struct {
	AllowedUsers []string `json:"allowedUsers"`
	AllowedTeams []string `json:"allowedTeams"`
}

func (p WorkloadIdentityPolicy) Allows(subject WorkloadIdentitySubject) bool {
	if subject.Profile == "" || subject.UserID == "" {
		return false
	}
	switch subject.Scope {
	case SubjectUser:
		if subject.TeamID != "" {
			return false
		}
	case SubjectTeam:
		if subject.TeamID == "" {
			return false
		}
	default:
		return false
	}
	teamID := subject.ResourceTeamID
	if teamID == "" {
		teamID = subject.TeamID
	}
	if teamID != "" {
		return slices.Contains(p.AllowedTeams, teamID)
	}
	return slices.Contains(p.AllowedUsers, subject.UserID)
}

// WorkloadIdentityGrant binds an authorization decision to the Manager and the
// complete profile revision that must be present on the selected Pod.
type WorkloadIdentityGrant struct {
	Subject   WorkloadIdentitySubject `json:"subject"`
	ManagerID string                  `json:"manager_id"`
	Revision  string                  `json:"revision"`
}

type WorkloadIdentityRunner struct {
	Profile  string `json:"profile"`
	Revision string `json:"revision"`
}

func (g *WorkloadIdentityGrant) Matches(managerID string, pod *WorkloadIdentityRunner) bool {
	if g == nil {
		return pod == nil
	}
	return pod != nil && g.ManagerID != "" && g.ManagerID == managerID &&
		g.Subject.Profile != "" && g.Subject.Profile == pod.Profile &&
		g.Revision != "" && g.Revision == pod.Revision
}

func WorkloadIdentityRevision(profile any) (string, error) {
	raw, err := json.Marshal(profile)
	if err != nil {
		return "", err
	}
	digest := sha256.Sum256(raw)
	return hex.EncodeToString(digest[:24]), nil
}
