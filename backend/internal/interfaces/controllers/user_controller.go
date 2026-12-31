package controllers

import (
	"fmt"
	"net/http"
	"sync"

	"github.com/labstack/echo/v4"
	"github.com/takutakahashi/agentapi-proxy/internal/usecases/ports/repositories"
	"github.com/takutakahashi/agentapi-proxy/pkg/auth"
)

// UserController handles user-related endpoints
type UserController struct {
	teamConfigRepo repositories.TeamConfigRepository
	usage          UsageFeatures
}

type UsageFeatures struct {
	Model   bool `json:"model"`
	Runtime bool `json:"runtime"`
}

type UserTeamResponse struct {
	TeamID      string `json:"team_id"`
	PrincipalID string `json:"principal_id"`
	Name        string `json:"name"`
}

// UserInfoResponse represents the response for /user/info endpoint
type UserInfoResponse struct {
	Usage          UsageFeatures      `json:"usage"`
	PrincipalID    string             `json:"principal_id"`
	Username       string             `json:"username"`
	Teams          []string           `json:"teams"`
	TeamPrincipals []UserTeamResponse `json:"team_principals,omitempty"`
	IsAdmin        bool               `json:"is_admin"`
}

// NewUserController creates a new UserController instance
func NewUserController(repo repositories.TeamConfigRepository, usage UsageFeatures) *UserController {
	return &UserController{teamConfigRepo: repo, usage: usage}
}

// GetName returns the name of this controller for logging
func (c *UserController) GetName() string {
	return "UserController"
}

// GetUserInfo handles GET /user/info requests
func (c *UserController) GetUserInfo(ctx echo.Context) error {
	user := auth.GetUserFromContext(ctx)
	if user == nil {
		return echo.NewHTTPError(http.StatusUnauthorized, "Authentication required")
	}

	response := UserInfoResponse{
		Usage:       c.usage,
		PrincipalID: string(user.ID()),
		Teams:       []string{},
		IsAdmin:     user.IsAdmin(),
	}
	if teamIDs, resolved := user.ResolvedTeamIDs(); resolved {
		response.Teams = teamIDs
	}

	if githubInfo := user.GitHubInfo(); githubInfo != nil {
		response.Username = githubInfo.Login()
		if _, resolved := user.ResolvedTeamIDs(); !resolved {
			for _, team := range githubInfo.Teams() {
				teamSlug := fmt.Sprintf("%s/%s", team.Organization, team.TeamSlug)
				response.Teams = append(response.Teams, teamSlug)
			}
		}
	} else {
		// Fallback for non-GitHub users (e.g., API token users)
		response.Username = user.Username()
	}
	if c.teamConfigRepo != nil {
		results := make([]*UserTeamResponse, len(response.Teams))
		sem := make(chan struct{}, 8)
		var group sync.WaitGroup
		for i, teamID := range response.Teams {
			group.Add(1)
			go func() {
				defer group.Done()
				sem <- struct{}{}
				defer func() { <-sem }()
				team, err := c.teamConfigRepo.FindByTeamID(ctx.Request().Context(), teamID)
				if err == nil {
					result := UserTeamResponse{TeamID: teamID, PrincipalID: team.PrincipalID(), Name: team.Name()}
					results[i] = &result
				}
			}()
		}
		group.Wait()
		for _, result := range results {
			if result != nil {
				response.TeamPrincipals = append(response.TeamPrincipals, *result)
			}
		}
	}

	return ctx.JSON(http.StatusOK, response)
}
