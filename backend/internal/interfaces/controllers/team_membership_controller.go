package controllers

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/labstack/echo/v4"
	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	ports "github.com/takutakahashi/agentapi-proxy/internal/usecases/ports/repositories"
	"github.com/takutakahashi/agentapi-proxy/pkg/auth"
)

type TeamMembershipController struct {
	teams       ports.TeamConfigRepository
	memberships ports.TeamMembershipRepository
	github      *GitHubConnectionsController
}

func NewTeamMembershipController(teams ports.TeamConfigRepository, memberships ports.TeamMembershipRepository, github *GitHubConnectionsController) *TeamMembershipController {
	return &TeamMembershipController{teams: teams, memberships: memberships, github: github}
}

type teamMemberResponse struct {
	entities.TeamMember
	Role   string `json:"role"`
	Direct bool   `json:"direct,omitempty"`
}

type teamMembershipResponse struct {
	Generation   int64           `json:"generation"`
	Capabilities map[string]bool `json:"capabilities"`

	Members                     []teamMemberResponse `json:"members"`
	UnlinkedExternalMemberCount int                  `json:"unlinked_external_member_count"`
	Sync                        teamSyncStatus       `json:"sync"`
}

type teamSyncStatus struct {
	Status      string    `json:"status"`
	SyncedAt    time.Time `json:"synced_at,omitempty"`
	SyncedBy    string    `json:"synced_by,omitempty"`
	Reason      string    `json:"reason,omitempty"`
	NextSyncAt  time.Time `json:"next_sync_at,omitempty"`
	OperationID string    `json:"operation_id,omitempty"`
}

type teamSyncResponse struct {
	OperationID                 string    `json:"operation_id"`
	SyncedAt                    time.Time `json:"synced_at"`
	NextSyncAt                  time.Time `json:"next_sync_at"`
	MemberCount                 int       `json:"member_count"`
	UnlinkedExternalMemberCount int       `json:"unlinked_external_member_count"`
	AddedCount                  int       `json:"added_count"`
	RemovedCount                int       `json:"removed_count"`
}

func (c *TeamMembershipController) Get(ctx echo.Context) error {
	team, err := c.loadTeam(ctx)
	if err != nil {
		return err
	}
	request := ctx.Request().Context()
	grant, ok := auth.AuthorizeMembership[auth.MembershipRead](request, team, nil)
	if !ok {
		return echo.ErrForbidden
	}
	snapshot, err := c.snapshot(request, team)
	if err != nil {
		return err
	}
	current, err := c.loadTeam(ctx)
	if err != nil || !grant.Matches(request, current, snapshot) {
		return echo.ErrConflict
	}
	result := membershipResponse(team, snapshot)
	_, syncAllowed := auth.AuthorizeMembership[auth.MembershipSync](request, team, snapshot)
	_, add := auth.AuthorizeMembership[auth.MembershipAdd](request, team, snapshot)
	_, remove := auth.AuthorizeMembership[auth.MembershipRemove](request, team, snapshot)
	_, role := auth.AuthorizeMembership[auth.MembershipRole](request, team, snapshot)
	direct := team.TeamID() == team.PrincipalID() && strings.HasPrefix(team.TeamID(), "team-") && len(team.OwnerIDs()) > 0
	result.Capabilities = map[string]bool{"sync": syncAllowed, "grant": direct && add, "revoke": direct && remove, "role": direct && role}
	ctx.Response().Header().Set("Cache-Control", "no-store")
	return ctx.JSON(http.StatusOK, result)
}

func (c *TeamMembershipController) Sync(ctx echo.Context) error {
	team, err := c.loadTeam(ctx)
	if err != nil {
		return err
	}
	grant, ok := auth.AuthorizeMembership[auth.MembershipSync](ctx.Request().Context(), team, nil)
	if !ok {
		return echo.NewHTTPError(http.StatusForbidden, "team access denied")
	}
	user := auth.GetUserFromContext(ctx)
	if user == nil {
		return echo.NewHTTPError(http.StatusUnauthorized, "authentication required")
	}
	principalID, err := c.github.PrincipalIDForUser(ctx.Request().Context(), user)
	if err != nil {
		return echo.NewHTTPError(http.StatusUnprocessableEntity, "a linked GitHub account is required").SetInternal(err)
	}
	builtInToken := strings.TrimSpace(strings.TrimPrefix(ctx.Request().Header.Get("Authorization"), "Bearer "))
	if !strings.HasPrefix(builtInToken, "gho_") && !strings.HasPrefix(builtInToken, "ghp_") && !strings.HasPrefix(builtInToken, "github_pat_") {
		builtInToken = ""
	}
	request, permit := newMembershipSync(ctx.Request().Context(), team, principalID, "manual", builtInToken, grant)
	result, err := c.syncTeam(request, team, permit)
	if errors.Is(err, ports.ErrTeamSyncRateLimited) {
		snapshot, _, _ := c.memberships.Get(ctx.Request().Context(), team.PrincipalID())
		retryAfter := 60
		if snapshot != nil {
			retryAfter = max(1, int(time.Until(snapshot.LastStartedAt.Add(time.Minute)).Seconds())+1)
		}
		ctx.Response().Header().Set("Retry-After", fmt.Sprintf("%d", retryAfter))
		return echo.NewHTTPError(http.StatusTooManyRequests, "team membership sync is limited to once per minute")
	}
	if errors.Is(err, ports.ErrTeamSyncInProgress) || errors.Is(err, ports.ErrTeamSyncConflict) {
		return echo.NewHTTPError(http.StatusConflict, "team membership sync is already in progress")
	}
	if err != nil {
		if strings.Contains(err.Error(), "no linked GitHub credential") || strings.Contains(err.Error(), "bindings") {
			return echo.NewHTTPError(http.StatusUnprocessableEntity, err.Error())
		}
		return echo.NewHTTPError(http.StatusBadGateway, "failed to synchronize GitHub team members").SetInternal(err)
	}
	return ctx.JSON(http.StatusOK, result)
}

func (c *TeamMembershipController) loadTeam(ctx echo.Context) (*entities.TeamConfig, error) {
	team, err := c.teams.FindByTeamID(ctx.Request().Context(), ctx.Param("team"))
	if err != nil || team == nil || team.TeamID() != ctx.Param("team") || team.PrincipalID() == "" {
		return nil, echo.NewHTTPError(http.StatusNotFound, "team config not found")
	}
	return team, nil
}

func (c *TeamMembershipController) syncTeam(ctx context.Context, team *entities.TeamConfig, permit membershipSync) (_ *teamSyncResponse, resultErr error) {
	actorPrincipalID, reason, builtInToken := permit.actor, permit.reason, permit.token
	if !permit.matches(ctx, team) {
		return nil, ports.ErrTeamSyncConflict
	}
	bindings := team.ExternalTeams()
	if len(bindings) == 0 {
		return nil, errors.New("team has no GitHub team bindings")
	}
	for _, binding := range bindings {
		if strings.ContainsAny(binding.Organization, "*?") || strings.ContainsAny(binding.TeamSlug, "*?") {
			return nil, errors.New("wildcard GitHub team bindings cannot be synchronized")
		}
	}
	operationID := uuid.NewString()
	previous, err := c.memberships.AcquireSync(ctx, team.PrincipalID(), operationID, time.Now().UTC())
	if err != nil {
		return nil, err
	}
	log.Printf("[TEAM_MEMBERSHIP_SYNC] started operation=%s team=%s actor=%s reason=%s bindings=%d", operationID, team.PrincipalID(), actorPrincipalID, reason, len(bindings))
	defer func() {
		if resultErr != nil {
			_ = c.memberships.ReleaseSync(context.Background(), team.PrincipalID(), operationID)
			log.Printf("[TEAM_MEMBERSHIP_SYNC] failed operation=%s team=%s reason=%s", operationID, team.PrincipalID(), reason)
		}
	}()

	externalByKey := make(map[string]*entities.ExternalTeamMember)
	for _, binding := range bindings {
		members, err := c.github.FetchExternalTeamMembers(ctx, actorPrincipalID, binding, builtInToken)
		if err != nil {
			return nil, err
		}
		for _, member := range members {
			key := externalIdentityKey(member.ConnectionID, member.GitHubUserID)
			if current := externalByKey[key]; current != nil {
				current.Sources = append(current.Sources, member.Sources...)
				continue
			}
			copy := member
			externalByKey[key] = &copy
		}
	}

	external := make([]entities.ExternalTeamMember, 0, len(externalByKey))
	memberByPrincipal := make(map[string]*entities.TeamMember)
	for _, value := range externalByKey {
		external = append(external, *value)
		principalID, found, err := c.github.PrincipalForExternalIdentity(ctx, value.ConnectionID, value.GitHubUserID)
		if err != nil {
			return nil, err
		}
		if !found {
			continue
		}
		ref := entities.ExternalIdentityRef{ConnectionID: value.ConnectionID, GitHubUserID: value.GitHubUserID}
		if current := memberByPrincipal[principalID]; current != nil {
			current.Sources = append(current.Sources, ref)
			continue
		}
		memberByPrincipal[principalID] = &entities.TeamMember{PrincipalID: principalID, Login: value.Login, Sources: []entities.ExternalIdentityRef{ref}}
	}
	members := make([]entities.TeamMember, 0, len(memberByPrincipal))
	for _, value := range memberByPrincipal {
		members = append(members, *value)
	}
	for _, value := range externalByKey {
		sort.Slice(value.Sources, func(i, j int) bool {
			left := value.Sources[i].ConnectionID + "\x00" + value.Sources[i].Organization + "\x00" + value.Sources[i].TeamSlug
			right := value.Sources[j].ConnectionID + "\x00" + value.Sources[j].Organization + "\x00" + value.Sources[j].TeamSlug
			return left < right
		})
	}
	for i := range members {
		sort.Slice(members[i].Sources, func(left, right int) bool {
			return externalIdentityKey(members[i].Sources[left].ConnectionID, members[i].Sources[left].GitHubUserID) < externalIdentityKey(members[i].Sources[right].ConnectionID, members[i].Sources[right].GitHubUserID)
		})
	}
	sort.Slice(external, func(i, j int) bool {
		return externalIdentityKey(external[i].ConnectionID, external[i].GitHubUserID) < externalIdentityKey(external[j].ConnectionID, external[j].GitHubUserID)
	})
	sort.Slice(members, func(i, j int) bool { return members[i].PrincipalID < members[j].PrincipalID })

	now := time.Now().UTC()
	snapshot := &entities.TeamMembershipSnapshot{TeamPrincipalID: team.PrincipalID(), ExternalMembers: external, Members: members, SyncedAt: now, SyncedBy: actorPrincipalID, SyncReason: reason}
	current, err := c.teams.FindByTeamID(ctx, team.TeamID())
	if err != nil || current == nil || ctx.Err() != nil || !permit.matches(ctx, current) {
		return nil, ports.ErrTeamSyncConflict
	}
	if err := c.memberships.Replace(ctx, snapshot, operationID); err != nil {
		return nil, err
	}
	previousIDs := make(map[string]struct{}, len(previous.Members))
	for _, member := range previous.Members {
		previousIDs[member.PrincipalID] = struct{}{}
	}
	currentIDs := make(map[string]struct{}, len(members))
	added := 0
	for _, member := range members {
		currentIDs[member.PrincipalID] = struct{}{}
		if _, exists := previousIDs[member.PrincipalID]; !exists {
			added++
		}
	}
	removed := 0
	for principalID := range previousIDs {
		if _, exists := currentIDs[principalID]; !exists {
			removed++
		}
	}
	log.Printf("[TEAM_MEMBERSHIP_SYNC] succeeded operation=%s team=%s actor=%s reason=%s members=%d unlinked=%d added=%d removed=%d", operationID, team.PrincipalID(), actorPrincipalID, reason, len(members), unlinkedExternalMemberCount(snapshot), added, removed)
	return &teamSyncResponse{OperationID: operationID, SyncedAt: now, NextSyncAt: previous.LastStartedAt.Add(time.Minute), MemberCount: len(members), UnlinkedExternalMemberCount: unlinkedExternalMemberCount(snapshot), AddedCount: added, RemovedCount: removed}, nil
}

// AutoSyncForPrincipal synchronizes only ccplant teams matched by the newly
// created or linked GitHub identity. Failures are returned for logging and do
// not roll back identity creation.
func (c *TeamMembershipController) AutoSyncForPrincipal(ctx context.Context, principalID, reason string) error {
	return c.AutoSyncForPrincipalWithToken(ctx, principalID, reason, "")
}

// AutoSyncForPrincipalWithToken also considers the built-in GitHub OAuth
// credential in addition to every linked connection credential.
func (c *TeamMembershipController) AutoSyncForPrincipalWithToken(ctx context.Context, principalID, reason, builtInToken string) error {
	live, _, err := c.github.ResolveLiveTeamMemberships(ctx, principalID)
	if err != nil {
		return err
	}
	if builtInToken != "" {
		if providerTeams, fetchErr := c.github.FetchBuiltInTeams(ctx, builtInToken); fetchErr == nil {
			live = append(live, providerTeams...)
		}
	}
	teams, err := c.teams.List(ctx)
	if err != nil {
		return err
	}
	matched := make(map[string]*entities.TeamConfig)
	for _, membership := range live {
		for _, team := range teams {
			for _, binding := range team.ExternalTeams() {
				if strings.EqualFold(binding.Organization, membership.Organization) && strings.EqualFold(binding.TeamSlug, membership.TeamSlug) {
					matched[team.PrincipalID()] = team
				}
			}
		}
	}
	var failures []error
	for _, team := range matched {
		request, permit := newMembershipSync(ctx, team, principalID, reason, builtInToken, auth.MembershipGrant[auth.MembershipSync]{})
		if _, err := c.syncTeam(request, team, permit); err != nil && !errors.Is(err, ports.ErrTeamSyncRateLimited) && !errors.Is(err, ports.ErrTeamSyncInProgress) {
			failures = append(failures, fmt.Errorf("sync team %s: %w", team.TeamID(), err))
		}
	}
	return errors.Join(failures...)
}

func membershipResponse(team *entities.TeamConfig, snapshot *entities.TeamMembershipSnapshot) teamMembershipResponse {
	status := "succeeded"
	if snapshot.SyncedAt.IsZero() {
		status = "never"
	}
	if snapshot.OperationID != "" && snapshot.LeaseUntil.After(time.Now()) {
		status = "running"
	}
	// Owners are persisted with the team and remain members across GitHub syncs.
	ownerIDs := team.OwnerIDs()
	members := make([]teamMemberResponse, 0, len(snapshot.Members)+len(ownerIDs))
	seen := make(map[string]bool, len(snapshot.Members))
	for _, d := range snapshot.Direct {
		if !team.IsOwner(d.PrincipalID) {
			members = append(members, teamMemberResponse{TeamMember: entities.TeamMember{PrincipalID: d.PrincipalID, Sources: []entities.ExternalIdentityRef{}}, Role: d.Role, Direct: true})
			seen[d.PrincipalID] = true
		}
	}
	for _, member := range snapshot.Members {
		if seen[member.PrincipalID] {
			continue
		}
		role := "member"
		if team.IsOwner(member.PrincipalID) {
			role = "admin"
		}
		members = append(members, teamMemberResponse{TeamMember: member, Role: role})
		seen[member.PrincipalID] = true
	}
	for _, ownerID := range ownerIDs {
		if !seen[ownerID] {
			members = append(members, teamMemberResponse{
				TeamMember: entities.TeamMember{PrincipalID: ownerID, Sources: []entities.ExternalIdentityRef{}},
				Role:       "admin",
			})
		}
	}
	sort.Slice(members, func(i, j int) bool { return members[i].PrincipalID < members[j].PrincipalID })
	sync := teamSyncStatus{Status: status, SyncedAt: snapshot.SyncedAt, SyncedBy: snapshot.SyncedBy, Reason: snapshot.SyncReason, OperationID: snapshot.OperationID}
	if !snapshot.LastStartedAt.IsZero() {
		sync.NextSyncAt = snapshot.LastStartedAt.Add(time.Minute)
	}
	return teamMembershipResponse{Generation: snapshot.Generation, Members: members, UnlinkedExternalMemberCount: unlinkedExternalMemberCount(snapshot), Sync: sync}
}

func unlinkedExternalMemberCount(snapshot *entities.TeamMembershipSnapshot) int {
	linked := make(map[string]struct{})
	for _, member := range snapshot.Members {
		for _, source := range member.Sources {
			linked[externalIdentityKey(source.ConnectionID, source.GitHubUserID)] = struct{}{}
		}
	}
	count := 0
	for _, member := range snapshot.ExternalMembers {
		if _, exists := linked[externalIdentityKey(member.ConnectionID, member.GitHubUserID)]; !exists {
			count++
		}
	}
	return count
}

func externalIdentityKey(connectionID string, githubUserID int64) string {
	return fmt.Sprintf("%s\x00%d", connectionID, githubUserID)
}

// Only live provider evidence selected in the identity callback can start an
// automatic sync. Manual sync must retain its authenticated grant as well.
type syncRequestKey struct{}
type syncRequest byte
type membershipSync struct {
	request                                         *syncRequest
	actor, reason, token, team, principal, revision string
	bindings                                        []entities.ExternalTeamBinding
	manual                                          auth.MembershipGrant[auth.MembershipSync]
}

func newMembershipSync(ctx context.Context, t *entities.TeamConfig, actor, reason, token string, manual auth.MembershipGrant[auth.MembershipSync]) (context.Context, membershipSync) {
	request := new(syncRequest)
	return context.WithValue(ctx, syncRequestKey{}, request), membershipSync{request: request, actor: actor, reason: reason, token: token, team: t.TeamID(), principal: t.PrincipalID(), revision: t.Revision(), bindings: t.ExternalTeams(), manual: manual}
}
func (g membershipSync) matches(ctx context.Context, t *entities.TeamConfig) bool {
	if ctx.Err() != nil || g.request == nil || ctx.Value(syncRequestKey{}) != g.request || g.actor == "" || g.team == "" || g.principal == "" || t == nil || t.TeamID() != g.team || t.PrincipalID() != g.principal || t.Revision() != g.revision || !slices.Equal(t.ExternalTeams(), g.bindings) {
		return false
	}
	switch g.reason {
	case "manual":
		return g.manual.Matches(ctx, t, nil)
	case "identity_created", "identity_linked":
		return true
	default:
		return false
	}
}
