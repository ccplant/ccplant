package auth

func (p AuthenticatedPrincipal) RunnerAdministrator() bool {
	return p.snapshot != nil && p.snapshot.runnerAdmin && !p.snapshot.teamOnly && !p.snapshot.sessionTeamCapability && !p.snapshot.tokenService
}
