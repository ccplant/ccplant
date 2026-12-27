package auth

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"github.com/takutakahashi/agentapi-proxy/pkg/authzscope"
)

func TestMemoryGrantBinding(t *testing.T) {
	p := authzscope.Principal{ActorID: "same", UserID: "same", TeamIDs: []string{"same"}, Admin: true}
	ctx := withAuthenticatedPrincipal(t.Context(), p, entities.MemoryPermissions()...)
	other := withAuthenticatedPrincipal(t.Context(), p, entities.MemoryPermissions()...)
	generic := withAuthenticatedPrincipal(t.Context(), p, entities.PermissionSessionRead, entities.PermissionSessionCreate, entities.PermissionAdmin)
	teamOnly := withScopedAuthenticatedPrincipal(t.Context(), p, true, entities.MemoryPermissions()...)
	for _, op := range entities.MemoryPermissions() {
		target := MemoryTarget{Scope: "user", ID: "item"}
		switch op {
		case entities.PermissionMemorySearch:
			target.ID = ""
			target.Query = "marker"
		case entities.PermissionMemoryUpdate, entities.PermissionMemoryDelete:
			target.Revision = "1"
		}
		_, ok := AuthorizeMemory(generic, op, target)
		require.False(t, ok)
		_, ok = AuthorizeMemory(teamOnly, op, target)
		require.False(t, ok)
		g, ok := AuthorizeMemory(ctx, op, target)
		require.True(t, ok)
		row := entities.Memory{ID: "item", Scope: "user", OwnerID: "same"}
		require.True(t, g.AllowsRow(ctx, op, target, row))
		require.False(t, g.Matches(other, op, target))
		for _, different := range entities.MemoryPermissions() {
			require.Equal(t, different == op, g.Matches(ctx, different, target))
		}
		for _, change := range []func(*MemoryTarget){
			func(v *MemoryTarget) { v.ID = "other" }, func(v *MemoryTarget) { v.Query = "changed" }, func(v *MemoryTarget) { v.Revision = "stale" }, func(v *MemoryTarget) { v.Scope = "team"; v.TeamID = "same" }} {
			modified := target
			change(&modified)
			require.False(t, g.Matches(ctx, op, modified))
		}
		row.OwnerID = "outside"
		require.False(t, g.AllowsRow(ctx, op, target, row))
		target.Scope = "team"
		target.TeamID = "outside"
		_, ok = AuthorizeMemory(ctx, op, target)
		require.False(t, ok)
		target.TeamID = "same"
		member, ok := AuthorizeMemory(teamOnly, op, target)
		require.True(t, ok)
		row.OwnerID = "same"
		require.False(t, member.AllowsRow(teamOnly, op, target, row))
		row.Scope = "team"
		row.TeamID = "same"
		require.True(t, member.AllowsRow(teamOnly, op, target, row))
		ended, cancel := context.WithCancel(ctx)
		cancel()
		require.False(t, g.Matches(ended, op, target))
	}
}
