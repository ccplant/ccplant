package auth

import (
	"context"
	"maps"
	"slices"

	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"github.com/takutakahashi/agentapi-proxy/pkg/sessionsettings"
)

type managedFileRuntimeKey struct{}
type managedFileGrantKey struct{}

// ManagedFileGrant binds a validated runtime to the snapshot and optional
// per-path preconditions. A human credential write is not a runtime sync.
type ManagedFileGrant struct {
	actor    AuthenticatedPrincipal
	files    []sessionsettings.ManagedFile
	expected map[string]string
}

func managedFileRuntime(ctx context.Context) context.Context {
	actor, _ := AuthenticatedPrincipalFromContext(ctx)
	return context.WithValue(ctx, managedFileRuntimeKey{}, actor)
}

func BindManagedFiles(ctx context.Context, owner string, files []sessionsettings.ManagedFile, expected map[string]string) (context.Context, bool) {
	actor, ok := AuthenticatedPrincipalFromContext(ctx)
	if !ok || ctx.Value(managedFileRuntimeKey{}) != actor || !CredentialGranted(ctx, owner, entities.PermissionCredentialsWrite) {
		return ctx, false
	}
	grant := ManagedFileGrant{actor, slices.Clone(files), maps.Clone(expected)}
	return context.WithValue(ctx, managedFileGrantKey{}, grant), true
}

func ManagedFilesGranted(ctx context.Context, owner string, files []sessionsettings.ManagedFile, expected map[string]string) bool {
	grant, ok := ctx.Value(managedFileGrantKey{}).(ManagedFileGrant)
	actor, authenticated := AuthenticatedPrincipalFromContext(ctx)
	return ok && authenticated && actor == grant.actor && CredentialGranted(ctx, owner, entities.PermissionCredentialsWrite) &&
		slices.Equal(grant.files, files) && (grant.expected == nil) == (expected == nil) && maps.Equal(grant.expected, expected)
}
