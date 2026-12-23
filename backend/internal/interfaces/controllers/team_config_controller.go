package controllers

import (
	"net/http"
	"sort"
	"strings"

	"github.com/labstack/echo/v4"
	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"github.com/takutakahashi/agentapi-proxy/internal/usecases/ports/repositories"
	"github.com/takutakahashi/agentapi-proxy/pkg/auth"
	"github.com/takutakahashi/agentapi-proxy/pkg/authzscope"
)

type TeamConfigController struct {
	repo           repositories.TeamConfigRepository
	membershipRepo repositories.TeamMembershipRepository
}

func (c *TeamConfigController) WithMembershipRepository(repo repositories.TeamMembershipRepository) *TeamConfigController {
	c.membershipRepo = repo
	return c
}

type TeamConfigResponse struct {
	TeamID      string   `json:"team_id"`
	PrincipalID string   `json:"principal_id"`
	Name        string   `json:"name"`
	GitHubTeams []string `json:"github_teams"`
}

type updateTeamConfigRequest struct {
	GitHubTeams []string `json:"github_teams"`
}

type createTeamConfigRequest struct {
	Name string `json:"name"`
}

type renameTeamRequest struct {
	Name string `json:"name"`
}

func NewTeamConfigController(repo repositories.TeamConfigRepository) *TeamConfigController {
	return &TeamConfigController{repo: repo}
}

func (c *TeamConfigController) List(ctx echo.Context) error {
	authz := auth.GetAuthorizationContext(ctx)
	if authz == nil {
		return echo.NewHTTPError(http.StatusForbidden, "team access denied")
	}
	teams, err := c.repo.List(ctx.Request().Context())
	if err != nil {
		return echo.NewHTTPError(http.StatusInternalServerError, "failed to list teams").SetInternal(err)
	}
	responses := make([]TeamConfigResponse, 0, len(teams))
	for _, team := range teams {
		if canAccessTeamConfig(authz, team) {
			responses = append(responses, teamConfigResponse(team))
		}
	}
	sort.Slice(responses, func(i, j int) bool { return responses[i].TeamID < responses[j].TeamID })
	return ctx.JSON(http.StatusOK, map[string]any{"teams": responses})
}

func (c *TeamConfigController) Create(ctx echo.Context) error {
	authz := auth.GetAuthorizationContext(ctx)
	if authz == nil || authz.User == nil {
		return echo.NewHTTPError(http.StatusForbidden, "authentication required")
	}
	var request createTeamConfigRequest
	if err := ctx.Bind(&request); err != nil {
		return echo.NewHTTPError(http.StatusBadRequest, "invalid request body")
	}
	name := strings.TrimSpace(request.Name)
	if name == "" {
		return echo.NewHTTPError(http.StatusBadRequest, "name is required")
	}
	existingTeams, err := c.repo.List(ctx.Request().Context())
	if err != nil {
		return echo.NewHTTPError(http.StatusInternalServerError, "failed to enforce team limits").SetInternal(err)
	}
	owned := 0
	for _, existing := range existingTeams {
		if strings.EqualFold(strings.TrimSpace(existing.Name()), name) {
			return echo.NewHTTPError(http.StatusConflict, "team name already exists")
		}
		for _, ownerID := range existing.OwnerIDs() {
			if ownerID == string(authz.User.ID()) {
				owned++
				break
			}
		}
	}
	if owned >= 20 && !authz.User.IsAdmin() {
		return echo.NewHTTPError(http.StatusTooManyRequests, "team creation limit reached")
	}
	var teamID string
	for attempts := 0; attempts < 3; attempts++ {
		generated, err := entities.NewTeamPrincipalID()
		if err != nil {
			return echo.NewHTTPError(http.StatusInternalServerError, "failed to generate team ID").SetInternal(err)
		}
		exists, err := c.repo.Exists(ctx.Request().Context(), generated)
		if err != nil {
			return echo.NewHTTPError(http.StatusInternalServerError, "failed to check team ID").SetInternal(err)
		}
		if !exists {
			teamID = generated
			break
		}
	}
	if teamID == "" {
		return echo.NewHTTPError(http.StatusInternalServerError, "failed to allocate unique team ID")
	}
	team := entities.NewTeamConfig(teamID, nil, nil)
	team.SetPrincipalID(teamID)
	team.SetName(name)
	team.SetOwnerIDs([]string{string(authz.User.ID())})
	saveCtx := ctx.Request().Context()
	if principal, ok := authzscope.FromContext(saveCtx); ok {
		// The new team cannot be in the request's memberships until it is saved.
		principal.TeamIDs = append([]string{teamID}, principal.TeamIDs...)
		saveCtx = authzscope.WithPrincipal(saveCtx, principal)
	}
	if err := c.repo.Save(saveCtx, team); err != nil {
		return echo.NewHTTPError(http.StatusInternalServerError, "failed to create team").SetInternal(err)
	}
	return ctx.JSON(http.StatusCreated, teamConfigResponse(team))
}

func (c *TeamConfigController) Get(ctx echo.Context) error {
	teamID := ctx.Param("team")
	team, err := c.repo.FindByTeamID(ctx.Request().Context(), teamID)
	if err != nil {
		return echo.NewHTTPError(http.StatusNotFound, "team config not found")
	}
	if !canAccessTeamConfig(auth.GetAuthorizationContext(ctx), team) {
		return echo.NewHTTPError(http.StatusForbidden, "team access denied")
	}
	return ctx.JSON(http.StatusOK, teamConfigResponse(team))
}

func (c *TeamConfigController) Rename(ctx echo.Context) error {
	team, err := c.repo.FindByTeamID(ctx.Request().Context(), ctx.Param("team"))
	if err != nil {
		return echo.NewHTTPError(http.StatusNotFound, "team config not found")
	}
	if !canManageTeam(auth.GetAuthorizationContext(ctx), team) {
		return echo.NewHTTPError(http.StatusForbidden, "team access denied")
	}
	var request renameTeamRequest
	if err := ctx.Bind(&request); err != nil {
		return echo.NewHTTPError(http.StatusBadRequest, "invalid request body")
	}
	name := strings.TrimSpace(request.Name)
	if name == "" {
		return echo.NewHTTPError(http.StatusBadRequest, "name is required")
	}
	team.SetName(name)
	if err := c.repo.Save(ctx.Request().Context(), team); err != nil {
		return echo.NewHTTPError(http.StatusInternalServerError, "failed to rename team").SetInternal(err)
	}
	return ctx.JSON(http.StatusOK, teamConfigResponse(team))
}

func (c *TeamConfigController) Delete(ctx echo.Context) error {
	teamID := ctx.Param("team")
	team, err := c.repo.FindByTeamID(ctx.Request().Context(), teamID)
	if err != nil {
		return echo.NewHTTPError(http.StatusNotFound, "team config not found")
	}
	if !canManageTeam(auth.GetAuthorizationContext(ctx), team) {
		return echo.NewHTTPError(http.StatusForbidden, "team access denied")
	}
	if err := c.repo.Delete(ctx.Request().Context(), teamID); err != nil {
		return echo.NewHTTPError(http.StatusInternalServerError, "failed to delete team").SetInternal(err)
	}
	if c.membershipRepo != nil {
		_ = c.membershipRepo.Delete(ctx.Request().Context(), team.PrincipalID())
	}
	return ctx.NoContent(http.StatusNoContent)
}

func (c *TeamConfigController) Update(ctx echo.Context) error {
	teamID := ctx.Param("team")
	var request updateTeamConfigRequest
	if err := ctx.Bind(&request); err != nil {
		return echo.NewHTTPError(http.StatusBadRequest, "invalid request body")
	}
	team, err := c.repo.FindByTeamID(ctx.Request().Context(), teamID)
	if err != nil {
		return echo.NewHTTPError(http.StatusNotFound, "team config not found")
	}
	if !canManageTeam(auth.GetAuthorizationContext(ctx), team) {
		return echo.NewHTTPError(http.StatusForbidden, "team access denied")
	}

	bindings := make([]entities.ExternalTeamBinding, 0, len(team.ExternalTeams())+len(request.GitHubTeams))
	for _, binding := range team.ExternalTeams() {
		if binding.ManagedBy == "discovery" {
			bindings = append(bindings, binding)
		}
	}
	seen := make(map[string]struct{}, len(bindings)+len(request.GitHubTeams))
	for _, binding := range bindings {
		seen[bindingKey(binding)] = struct{}{}
	}
	for _, githubTeam := range request.GitHubTeams {
		parts := strings.Split(strings.ToLower(strings.TrimSpace(githubTeam)), "/")
		if len(parts) != 2 || parts[0] == "" || parts[1] == "" {
			return echo.NewHTTPError(http.StatusBadRequest, "github team must use org/slug format")
		}
		binding := entities.ExternalTeamBinding{Organization: parts[0], TeamSlug: parts[1], ManagedBy: "api"}
		if !canBindExternalGitHubTeam(auth.GetAuthorizationContext(ctx), binding) {
			return echo.NewHTTPError(http.StatusForbidden, "GitHub team membership required")
		}
		key := bindingKey(binding)
		if _, exists := seen[key]; exists {
			return echo.NewHTTPError(http.StatusConflict, "external GitHub team is already mapped")
		}
		seen[key] = struct{}{}
		bindings = append(bindings, binding)
	}
	allTeams, err := c.repo.List(ctx.Request().Context())
	if err != nil {
		return echo.NewHTTPError(http.StatusInternalServerError, "failed to validate team mappings").SetInternal(err)
	}
	for _, other := range allTeams {
		if other.TeamID() == teamID {
			continue
		}
		for _, otherBinding := range other.ExternalTeams() {
			if _, exists := seen[bindingKey(otherBinding)]; exists {
				return echo.NewHTTPError(http.StatusConflict, "external GitHub team is already mapped to another ccplant team")
			}
		}
	}
	sort.Slice(bindings, func(i, j int) bool { return bindingKey(bindings[i]) < bindingKey(bindings[j]) })
	team.SetExternalTeams(bindings)
	if err := c.repo.Save(ctx.Request().Context(), team); err != nil {
		return echo.NewHTTPError(http.StatusInternalServerError, "failed to save team config").SetInternal(err)
	}
	return ctx.JSON(http.StatusOK, teamConfigResponse(team))
}

func canBindExternalGitHubTeam(authz *auth.AuthorizationContext, binding entities.ExternalTeamBinding) bool {
	if authz == nil || authz.User == nil {
		return false
	}
	if authz.TeamScope.IsAdmin {
		return true
	}
	githubInfo := authz.User.GitHubInfo()
	if githubInfo == nil {
		return false
	}
	for _, team := range githubInfo.Teams() {
		if strings.EqualFold(team.Organization, binding.Organization) && strings.EqualFold(team.TeamSlug, binding.TeamSlug) {
			return true
		}
	}
	return false
}

func canManageTeam(authz *auth.AuthorizationContext, team *entities.TeamConfig) bool {
	if len(team.OwnerIDs()) == 0 {
		return canAccessTeamConfig(authz, team)
	}
	return authz != nil && (authz.TeamScope.IsAdmin ||
		(authz.User != nil && team.IsOwner(string(authz.User.ID()))))
}

func canAccessTeamConfig(authz *auth.AuthorizationContext, team *entities.TeamConfig) bool {
	if authz == nil {
		return false
	}
	principalID := strings.TrimSpace(team.PrincipalID())
	if authz.TeamScope.IsAdmin || authz.CanAccessTeam(team.TeamID()) || (principalID != "" && authz.CanAccessTeam(principalID)) ||
		(authz.User != nil && team.IsOwner(string(authz.User.ID()))) {
		return true
	}
	for _, binding := range team.ExternalTeams() {
		for _, memberTeam := range authz.TeamScope.Teams {
			if strings.EqualFold(strings.TrimSpace(memberTeam), binding.GitHubTeam()) {
				return true
			}
		}
	}
	return false
}

func bindingKey(binding entities.ExternalTeamBinding) string {
	return strings.ToLower(binding.Organization) + "\x00" + strings.ToLower(binding.TeamSlug)
}

func teamConfigResponse(team *entities.TeamConfig) TeamConfigResponse {
	bindings := team.ExternalTeams()
	githubTeams := make([]string, 0, len(bindings))
	for _, binding := range bindings {
		githubTeams = append(githubTeams, binding.GitHubTeam())
	}
	return TeamConfigResponse{TeamID: team.TeamID(), PrincipalID: team.PrincipalID(), Name: team.Name(), GitHubTeams: githubTeams}
}
