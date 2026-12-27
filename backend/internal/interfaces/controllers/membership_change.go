package controllers

import (
	"context"
	"errors"
	"net/http"
	"strconv"

	"github.com/labstack/echo/v4"
	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	ports "github.com/takutakahashi/agentapi-proxy/internal/usecases/ports/repositories"
	"github.com/takutakahashi/agentapi-proxy/pkg/auth"
)

type membershipWriter interface {
	Change(context.Context, ports.TeamConfigRepository, string, auth.MembershipChange) error
}

func (c *TeamMembershipController) Add(ctx echo.Context) error {
	return changeMember[auth.MembershipAdd](c, ctx)
}
func (c *TeamMembershipController) Remove(ctx echo.Context) error {
	return changeMember[auth.MembershipRemove](c, ctx)
}
func (c *TeamMembershipController) UpdateRole(ctx echo.Context) error {
	return changeMember[auth.MembershipRole](c, ctx)
}

func (c *TeamMembershipController) snapshot(ctx context.Context, t *entities.TeamConfig) (*entities.TeamMembershipSnapshot, error) {
	s, found, err := c.memberships.Get(ctx, t.PrincipalID())
	if err != nil {
		return nil, echo.ErrServiceUnavailable
	}
	if !found {
		return &entities.TeamMembershipSnapshot{TeamPrincipalID: t.PrincipalID()}, nil
	}
	if s == nil || s.TeamPrincipalID != t.PrincipalID() {
		return nil, echo.ErrConflict
	}
	return s, nil
}

func changeMember[Op interface {
	auth.MembershipAdd | auth.MembershipRemove | auth.MembershipRole
}](c *TeamMembershipController, ctx echo.Context) error {
	req := ctx.Request().Context()
	team, err := c.loadTeam(ctx)
	if err != nil {
		return err
	}
	s, err := c.snapshot(req, team)
	if err != nil {
		return err
	}
	g, ok := auth.AuthorizeMembership[Op](req, team, s)
	if !ok {
		return echo.ErrForbidden
	}
	var input struct {
		ID       string `json:"principal_id"`
		Role     string `json:"role"`
		Expected *int64 `json:"expected_generation"`
	}
	var op Op
	if _, remove := any(op).(auth.MembershipRemove); remove {
		expected, err := strconv.ParseInt(ctx.QueryParam("expected_generation"), 10, 64)
		if err != nil {
			return echo.ErrBadRequest
		}
		input.Expected = &expected
	} else if ctx.Bind(&input) != nil || input.Expected == nil {
		return echo.ErrBadRequest
	}
	if _, add := any(op).(auth.MembershipAdd); add {
		if input.Role != "" && input.Role != "member" {
			return echo.ErrBadRequest
		}
		input.Role = "member"
	} else {
		if input.ID != "" && input.ID != ctx.Param("principal") {
			return echo.ErrBadRequest
		}
		input.ID = ctx.Param("principal")
	}
	if *input.Expected != s.Generation {
		return echo.ErrConflict
	}
	change, ok := auth.BindMembershipChange(req, g, team, s, input.ID, input.Role, *input.Expected)
	if !ok {
		return echo.ErrForbidden
	}
	repo, ok := c.memberships.(membershipWriter)
	if !ok {
		return echo.ErrServiceUnavailable
	}
	if err := repo.Change(req, c.teams, team.PrincipalID(), change); err != nil {
		if errors.Is(err, ports.ErrTeamSyncConflict) {
			return echo.ErrConflict
		}
		return echo.ErrServiceUnavailable
	}
	return ctx.NoContent(http.StatusNoContent)
}
