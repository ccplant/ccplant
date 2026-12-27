package auth

import (
	core "github.com/takutakahashi/agentapi-proxy/internal/core/sessionrunner"
	"github.com/takutakahashi/agentapi-proxy/pkg/authzscope"
)

func (p AuthenticatedPrincipal) RunnerAdministrator() bool {
	return p.snapshot != nil && p.snapshot.runnerAdmin && !p.snapshot.teamOnly && !p.snapshot.sessionTeamCapability && !p.snapshot.tokenService
}

func (p AuthenticatedPrincipal) CanManageRunnerPool(pool string, bindings []*core.Binding) bool {
	if p.snapshot == nil || pool == "" || p.snapshot.sessionTeamCapability {
		return false
	}
	s := p.snapshot.storage
	if s.Admin && !p.snapshot.teamOnly {
		return true
	}
	for _, b := range bindings {
		if b == nil || b.SubjectID == "" || !b.Enabled || b.Pool != pool || !b.GrantsManage() {
			continue
		}
		if b.SubjectType == core.SubjectUser && !p.snapshot.teamOnly && s.ActorID == b.SubjectID || b.SubjectType == core.SubjectTeam && authzscope.AllowsTeamMembership(b.SubjectID, s.TeamIDs) {
			return true
		}
	}
	return false
}
