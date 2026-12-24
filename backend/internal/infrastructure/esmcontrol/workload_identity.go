package esmcontrol

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"

	core "github.com/takutakahashi/agentapi-proxy/internal/core/sessionrunner"
)

const WorkloadIdentityPath = "/internal/esm-management/workload-identity/authorize"

type workloadIdentityTunnel interface {
	Do(context.Context, string, string, string, *http.Request) (*http.Response, error)
}

func AuthorizeWorkloadIdentity(ctx context.Context, tunnel workloadIdentityTunnel, managerID string, subject core.WorkloadIdentitySubject) (string, error) {
	if tunnel == nil || managerID == "" {
		return "", fmt.Errorf("workload identity requires a connected session manager")
	}
	// Send the effective policy subject to Managers, including those that
	// only understand the original user and team scopes.
	if subject.ResourceTeamID != "" {
		subject.Scope, subject.TeamID = core.SubjectTeam, subject.ResourceTeamID
		subject.ResourceTeamID = ""
	}
	body, err := json.Marshal(subject)
	if err != nil {
		return "", err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://manager"+WorkloadIdentityPath, bytes.NewReader(body))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	response, err := tunnel.Do(ctx, managerID, "", "", req)
	if err != nil {
		return "", err
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode == http.StatusForbidden {
		return "", core.ErrUnauthorized
	}
	if response.StatusCode != http.StatusOK {
		return "", fmt.Errorf("session manager workload identity authorization returned HTTP %d", response.StatusCode)
	}
	var result struct {
		Revision string `json:"revision"`
	}
	if err := json.NewDecoder(response.Body).Decode(&result); err != nil {
		return "", err
	}
	if result.Revision == "" {
		return "", fmt.Errorf("session manager returned an empty workload identity revision")
	}
	return result.Revision, nil
}
