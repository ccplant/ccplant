package sessionrunner

import "time"

const InitialClaimWait = 15 * time.Minute

// Never treat a requeue or an expired lease as an unstarted session.
func (a *Allocation) InitialWait() bool {
	return a != nil && a.Generation == 1 && a.Attempts == 0 && a.ManagerID == "" && a.RunnerID == "" &&
		a.RunnerRegistration == "" && a.LeaseID == "" && a.LeaseExpiresAt.IsZero() && !a.CreatedAt.IsZero() &&
		len(a.AuthorizedManagerIDs) == 1 && a.AuthorizedManagerIDs[0] != "" && a.Status == AllocationPending
}
