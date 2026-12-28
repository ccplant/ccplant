package repositories

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"github.com/takutakahashi/agentapi-proxy/pkg/apitoken"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/validation"
	"k8s.io/client-go/kubernetes/fake"
)

func newTestPersonalToken(id, secret string) *entities.APIToken {
	return entities.NewAPIToken(id, secret, secret[:8], "test personal",
		entities.APITokenScopeUser, entities.UserID("user-1"), "",
		[]entities.Permission{entities.PermissionSessionRead}, nil, entities.UserID("user-1"))
}

func newTestTeamToken(id, secret string) *entities.APIToken {
	return entities.NewAPIToken(id, secret, secret[:8], "test team",
		entities.APITokenScopeTeam, entities.UserID("sa-org-team"), "org/team",
		[]entities.Permission{entities.PermissionSessionCreate, entities.PermissionSessionRead},
		nil, entities.UserID("creator-1"))
}

func TestKubernetesAPITokenRepository_CreateAndGet(t *testing.T) {
	client := fake.NewSimpleClientset()
	repo := NewKubernetesAPITokenRepository(client, "default")
	ctx := context.Background()

	tok := newTestPersonalToken("tok_1", "apt_secret_1")
	if err := repo.Create(ctx, tok); err != nil {
		t.Fatalf("Create failed: %v", err)
	}

	got, err := repo.GetByID(ctx, "tok_1")
	if err != nil {
		t.Fatalf("GetByID failed: %v", err)
	}
	if got.Secret() != "apt_secret_1" {
		t.Errorf("Secret = %q", got.Secret())
	}
	if got.UserID() != entities.UserID("user-1") {
		t.Errorf("UserID = %q", got.UserID())
	}
	if got.Scope() != entities.APITokenScopeUser {
		t.Errorf("Scope = %q", got.Scope())
	}

	// Verify labels/annotations
	s, err := client.CoreV1().Secrets("default").Get(ctx, repo.secretName("tok_1"), metav1.GetOptions{})
	if err != nil {
		t.Fatalf("secret not found: %v", err)
	}
	if s.Labels[LabelAPIToken] != "true" {
		t.Errorf("missing api-token label")
	}
	if s.Labels[LabelAPITokenScope] != "user" {
		t.Errorf("scope label = %q", s.Labels[LabelAPITokenScope])
	}
	if s.Annotations[AnnotationAPITokenOwnerID] != "user-1" {
		t.Errorf("owner annotation = %q", s.Annotations[AnnotationAPITokenOwnerID])
	}
	if _, ok := s.Data[SecretKeyAPITokenSecret]; !ok {
		t.Errorf("missing secret data key")
	}
}

func TestKubernetesAPITokenRepository_CreateAlreadyExists(t *testing.T) {
	client := fake.NewSimpleClientset()
	repo := NewKubernetesAPITokenRepository(client, "default")
	ctx := context.Background()

	tok := newTestPersonalToken("tok_dup", "apt_aaaaaaaaaaaaaaaa")
	if err := repo.Create(ctx, tok); err != nil {
		t.Fatalf("first Create: %v", err)
	}
	err := repo.Create(ctx, tok)
	if err != entities.ErrAPITokenAlreadyExists {
		t.Errorf("expected ErrAPITokenAlreadyExists, got %v", err)
	}
}

func TestKubernetesAPITokenRepository_GetByIDNotFound(t *testing.T) {
	client := fake.NewSimpleClientset()
	repo := NewKubernetesAPITokenRepository(client, "default")
	_, err := repo.GetByID(context.Background(), "nope")
	if err != entities.ErrAPITokenNotFound {
		t.Errorf("expected ErrAPITokenNotFound, got %v", err)
	}
}

func TestKubernetesAPITokenRepository_GetBySecret(t *testing.T) {
	client := fake.NewSimpleClientset()
	repo := NewKubernetesAPITokenRepository(client, "default")
	ctx := context.Background()

	tok := newTestTeamToken("tok_team", "apt_team_secretxxx")
	if err := repo.Create(ctx, tok); err != nil {
		t.Fatalf("Create: %v", err)
	}
	got, err := repo.GetBySecret(ctx, "apt_team_secretxxx")
	if err != nil {
		t.Fatalf("GetBySecret: %v", err)
	}
	if got.ID() != "tok_team" {
		t.Errorf("ID = %q", got.ID())
	}

	if _, err := repo.GetBySecret(ctx, "nonexistent"); err != entities.ErrAPITokenNotFound {
		t.Errorf("expected ErrAPITokenNotFound, got %v", err)
	}
}

func TestKubernetesAPITokenRepository_ListByOwnerAndTeam(t *testing.T) {
	client := fake.NewSimpleClientset()
	repo := NewKubernetesAPITokenRepository(client, "default")
	ctx := context.Background()

	_ = repo.Create(ctx, newTestPersonalToken("tok_p1", "apt_p1aaaaaaaaaaaa"))
	_ = repo.Create(ctx, newTestPersonalToken("tok_p2", "apt_p2aaaaaaaaaaaa"))
	_ = repo.Create(ctx, newTestTeamToken("tok_t1", "apt_t1aaaaaaaaaaaa"))

	personal, err := repo.ListByOwner(ctx, entities.UserID("user-1"))
	if err != nil {
		t.Fatalf("ListByOwner: %v", err)
	}
	if len(personal) != 2 {
		t.Errorf("personal count = %d want 2", len(personal))
	}

	team, err := repo.ListByTeam(ctx, "org/team")
	if err != nil {
		t.Fatalf("ListByTeam: %v", err)
	}
	if len(team) != 1 {
		t.Errorf("team count = %d want 1", len(team))
	}

	all, err := repo.ListAll(ctx)
	if err != nil {
		t.Fatalf("ListAll: %v", err)
	}
	if len(all) != 3 {
		t.Errorf("all count = %d want 3", len(all))
	}
}

func TestKubernetesAPITokenRepository_DeleteIdempotent(t *testing.T) {
	client := fake.NewSimpleClientset()
	repo := NewKubernetesAPITokenRepository(client, "default")
	ctx := context.Background()

	_ = repo.Create(ctx, newTestPersonalToken("tok_del", "apt_dellllllllllll"))
	if err := repo.Delete(ctx, "tok_del"); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	// idempotent: deleting again returns nil
	if err := repo.Delete(ctx, "tok_del"); err != nil {
		t.Errorf("idempotent Delete: %v", err)
	}
	if _, err := repo.GetByID(ctx, "tok_del"); err != entities.ErrAPITokenNotFound {
		t.Errorf("expected not found after delete, got %v", err)
	}
}

func TestKubernetesAPITokenRepository_ExpiresAtRoundTrip(t *testing.T) {
	client := fake.NewSimpleClientset()
	repo := NewKubernetesAPITokenRepository(client, "default")
	ctx := context.Background()

	exp := time.Date(2030, 1, 2, 3, 4, 5, 0, time.UTC)
	tok := entities.NewAPIToken("tok_exp", "apt_expxxxxxxxxxxxx", "apt_expxxxxxxxxxxxx", "expiring",
		entities.APITokenScopeUser, entities.UserID("u"), "",
		[]entities.Permission{entities.PermissionSessionRead}, &exp, entities.UserID("u"))
	if err := repo.Create(ctx, tok); err != nil {
		t.Fatalf("Create: %v", err)
	}
	got, err := repo.GetByID(ctx, "tok_exp")
	if err != nil {
		t.Fatalf("GetByID: %v", err)
	}
	if got.ExpiresAt() == nil || !got.ExpiresAt().Equal(exp) {
		t.Errorf("ExpiresAt = %v want %v", got.ExpiresAt(), exp)
	}
}

func TestKubernetesAPITokenRepository_ForceMigrationAnnotationsPreserved(t *testing.T) {
	// Verify that annotation-based migration markers survive a round trip
	// through the repository. The annotations are written by the migration
	// helper via a direct Secret patch, so this test confirms the labels
	// written by Create survive Get.
	client := fake.NewSimpleClientset()
	repo := NewKubernetesAPITokenRepository(client, "default")
	ctx := context.Background()

	tok := newTestPersonalToken("tok_mig", "apt_migaaaaaaaaaaaa")
	if err := repo.Create(ctx, tok); err != nil {
		t.Fatalf("Create: %v", err)
	}
	// Simulate migration annotation patch
	_, err := client.CoreV1().Secrets("default").Update(ctx,
		&corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{
				Name:      repo.secretName("tok_mig"),
				Namespace: "default",
				Labels: map[string]string{
					LabelAPIToken:      "true",
					LabelAPITokenScope: "user",
					LabelAPITokenOwner: "user-1",
				},
				Annotations: map[string]string{
					AnnotationAPITokenOwnerID:           "user-1",
					AnnotationAPITokenCreatedBy:         "user-1",
					AnnotationAPITokenMigratedFrom:      "personal-api-key",
					AnnotationAPITokenMigrationSourceID: "user-1",
				},
			},
			Type: corev1.SecretTypeOpaque,
		}, metav1.UpdateOptions{})
	if err != nil {
		t.Fatalf("update annotations: %v", err)
	}
	s, err := client.CoreV1().Secrets("default").Get(ctx, repo.secretName("tok_mig"), metav1.GetOptions{})
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if s.Annotations[AnnotationAPITokenMigratedFrom] != "personal-api-key" {
		t.Errorf("migration annotation lost: %v", s.Annotations)
	}
}

// TestAPITokenSecretName_DNSSafeBoundedDeterministic verifies that the Secret
// name derived from any public token ID is a valid RFC-1123 DNS subdomain,
// bounded in length, deterministic, and collision-resistant. This guards
// against the dev crash where token IDs such as "tok_migrate-personal-..."
// (or randomly generated "tok_<hex>") carried an underscore from the "tok_"
// prefix, which is illegal in a Kubernetes resource name.
func TestAPITokenSecretName_DNSSafeBoundedDeterministic(t *testing.T) {
	// Cover: randomly generated token IDs, migration IDs with punctuation,
	// long migration source identifiers, and the bare prefix edge case.
	cases := []string{
		// random generated IDs (tok_ + hex) carry an underscore from prefix
		"tok_0123456789abcdef0123456789abcdef",
		// migration personal id: underscore + dashes + user handle
		"tok_migrate-personal-takutakahashi",
		// migration team id: underscores + slashes from a team id
		"tok_migrate-org-team",
		// long migration source (arbitrary email / org path) collapsed by
		// sanitizeForID; still produces a tok_-prefixed id with underscore
		"tok_migrate-personal-user-name-with-dots-and-slashes/org.subteam",
		// very long value exercising the length bound
		"tok_" + strings.Repeat("a", 500),
		// empty token id (defensive)
		"",
	}

	seen := map[string]string{} // name -> tokenID, for collision check
	for _, tokenID := range cases {
		name := apiTokenSecretName(tokenID)

		// 1. DNS-1123 subdomain validity (the bug: underscores/long rejected)
		if errs := validation.IsDNS1123Subdomain(name); len(errs) > 0 {
			t.Errorf("apiTokenSecretName(%q) = %q not a valid DNS subdomain: %v", tokenID, name, errs)
		}

		// 2. Bounded length (well under 253)
		if len(name) > 253 {
			t.Errorf("apiTokenSecretName(%q) name too long: %d", tokenID, len(name))
		}

		// 3. Must always carry the prefix and never embed the raw token id
		if !strings.HasPrefix(name, APITokenSecretPrefix) {
			t.Errorf("apiTokenSecretName(%q) missing prefix: %q", tokenID, name)
		}
		if tokenID != "" && strings.Contains(name, tokenID) {
			t.Errorf("apiTokenSecretName(%q) leaked raw token id into name %q", tokenID, name)
		}

		// 4. Deterministic: same input -> same name
		if apiTokenSecretName(tokenID) != name {
			t.Errorf("apiTokenSecretName(%q) not deterministic", tokenID)
		}

		// 5. Collision resistance: distinct inputs -> distinct names
		if prev, dup := seen[name]; dup && prev != tokenID {
			t.Errorf("collision: apiTokenSecretName(%q) == apiTokenSecretName(%q) = %q", prev, tokenID, name)
		}
		seen[name] = tokenID
	}
}

// TestAPITokenSecretName_DistinctFromPrefixOnly ensures the hash is actually
// applied (the name is longer than the bare prefix).
func TestAPITokenSecretName_DistinctFromPrefixOnly(t *testing.T) {
	name := apiTokenSecretName("tok_anything")
	if name == APITokenSecretPrefix {
		t.Fatal("secret name collapsed to prefix only; hash not applied")
	}
	// SHA-256 hex is 64 chars; prefix is len(APITokenSecretPrefix).
	wantLen := len(APITokenSecretPrefix) + 64
	if len(name) != wantLen {
		t.Errorf("name length = %d, want %d (prefix + 64 hex chars)", len(name), wantLen)
	}
}

// TestKubernetesAPITokenRepository_UnderscoreAndMigrationIDCRUD exercises the
// full repository round trip using token IDs that would have crashed a real
// cluster (underscore from the "tok_" prefix, long migration-style ids). The
// fake client does not validate names, so we additionally assert the produced
// Secret name passes RFC-1123 validation -- the guarantee a real apiserver
// enforces.
func TestKubernetesAPITokenRepository_UnderscoreAndMigrationIDCRUD(t *testing.T) {
	client := fake.NewSimpleClientset()
	repo := NewKubernetesAPITokenRepository(client, "default")
	ctx := context.Background()

	tokenIDs := []string{
		"tok_migrate-personal-takutakahashi",                    // underscore + dashes
		"tok_" + strings.Repeat("a", 120),                       // long random id
		apitoken.MigrationTokenID("personal-user.name+tag/org"), // punctuation source
	}

	// Create tokens and assert the persisted Secret name is DNS-safe.
	tokens := make([]*entities.APIToken, 0, len(tokenIDs))
	for i, id := range tokenIDs {
		secret := "apt_" + id + strings.Repeat("x", 8)
		tok := entities.NewAPIToken(id, secret, secret[:8], "n",
			entities.APITokenScopeUser, entities.UserID("user-1"), "",
			[]entities.Permission{entities.PermissionSessionRead}, nil, entities.UserID("user-1"))
		if err := repo.Create(ctx, tok); err != nil {
			t.Fatalf("Create(%q): %v", id, err)
		}
		tokens = append(tokens, tok)

		name := repo.secretName(id)
		if errs := validation.IsDNS1123Subdomain(name); len(errs) > 0 {
			t.Errorf("case %d: secret name %q invalid DNS subdomain: %v", i, name, errs)
		}
		// Confirm the Secret actually exists under the hashed name.
		s, err := client.CoreV1().Secrets("default").Get(ctx, name, metav1.GetOptions{})
		if err != nil {
			t.Fatalf("case %d: secret %q not found: %v", i, name, err)
		}
		// Metadata retains the original public ID (storage name decoupled).
		if s.Annotations[AnnotationAPITokenOwnerID] != "user-1" {
			t.Errorf("case %d: owner annotation lost: %v", i, s.Annotations)
		}
	}

	// Deterministic Get/Delete/annotation: each lookup must resolve to the
	// exact resource Create wrote.
	for i, tok := range tokens {
		got, err := repo.GetByID(ctx, tok.ID())
		if err != nil {
			t.Fatalf("case %d: GetByID(%q): %v", i, tok.ID(), err)
		}
		if got.ID() != tok.ID() {
			t.Errorf("case %d: GetByID id = %q want %q (metadata must retain public id)", i, got.ID(), tok.ID())
		}

		// Annotation must target the same resource.
		if err := repo.ApplyMigrationAnnotations(ctx, tok.ID(), "personal-api-key", "src-"+tok.ID()); err != nil {
			t.Fatalf("case %d: ApplyMigrationAnnotations(%q): %v", i, tok.ID(), err)
		}
		s, _ := client.CoreV1().Secrets("default").Get(ctx, repo.secretName(tok.ID()), metav1.GetOptions{})
		if s == nil || s.Annotations[AnnotationAPITokenMigratedFrom] != "personal-api-key" {
			t.Fatalf("case %d: annotation not applied to %q", i, repo.secretName(tok.ID()))
		}

		// Idempotent delete via the same derived name.
		if err := repo.Delete(ctx, tok.ID()); err != nil {
			t.Fatalf("case %d: Delete(%q): %v", i, tok.ID(), err)
		}
		if _, err := repo.GetByID(ctx, tok.ID()); err != entities.ErrAPITokenNotFound {
			t.Errorf("case %d: expected not found after delete, got %v", i, err)
		}
	}
}

// TestKubernetesAPITokenRepository_RandomGeneratedIDCRUD uses the real token
// ID generator (which emits "tok_" + random hex, carrying the underscore
// prefix) to confirm a freshly minted token persists under a DNS-safe name.
func TestKubernetesAPITokenRepository_RandomGeneratedIDCRUD(t *testing.T) {
	client := fake.NewSimpleClientset()
	repo := NewKubernetesAPITokenRepository(client, "default")
	ctx := context.Background()

	id, err := apitoken.GenerateTokenID()
	if err != nil {
		t.Fatalf("GenerateTokenID: %v", err)
	}
	if !strings.HasPrefix(id, apitoken.TokenIDPrefix) {
		t.Fatalf("generated id %q missing tok_ prefix", id)
	}
	name := repo.secretName(id)
	if errs := validation.IsDNS1123Subdomain(name); len(errs) > 0 {
		t.Fatalf("generated id secret name %q invalid DNS subdomain: %v", name, errs)
	}

	tok := newTestPersonalToken(id, "apt_randomsecretxxx")
	if err := repo.Create(ctx, tok); err != nil {
		t.Fatalf("Create: %v", err)
	}
	got, err := repo.GetByID(ctx, id)
	if err != nil {
		t.Fatalf("GetByID: %v", err)
	}
	if got.ID() != id {
		t.Errorf("id = %q want %q", got.ID(), id)
	}
}

func TestAPITokenProfilePermissionVersion(t *testing.T) {
	repo := NewKubernetesAPITokenRepository(fake.NewSimpleClientset(), "test")
	for _, tc := range []struct {
		name  string
		token *entities.APIToken
		write bool
	}{
		{"session create", newTestTeamToken("team", "test-team-token"), true},
		{"session read only", newTestPersonalToken("reader", "test-read-token"), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			secret, err := repo.toSecret(tc.token)
			require.NoError(t, err)
			current, err := repo.fromSecret(secret)
			require.NoError(t, err)
			require.NotContains(t, current.Permissions(), entities.PermissionProfileUpdate)
			require.NotContains(t, current.Permissions(), entities.PermissionProfileSecretDetach)
			require.NotContains(t, current.Permissions(), entities.PermissionWorkspaceRead)
			require.NotContains(t, current.Permissions(), entities.PermissionWorkspaceUse)
			require.NotContains(t, current.Permissions(), entities.PermissionProfileRead)
			require.NotContains(t, current.Permissions(), entities.PermissionPersonalAPIKeyRead)
			require.NotContains(t, current.Permissions(), entities.PermissionPersonalAPIKeyIssue)

			var metadata apiTokenMetadataJSON
			require.NoError(t, json.Unmarshal(secret.Data[SecretKeyAPITokenMetadata], &metadata))
			require.Equal(t, explicitAPITokenPermissionVersion, metadata.PermissionVersion)
			metadata.PermissionVersion = personalAPIKeyPermissionVersion
			secret.Data[SecretKeyAPITokenMetadata], err = json.Marshal(metadata)
			require.NoError(t, err)
			workspaceLegacy, err := repo.fromSecret(secret)
			require.NoError(t, err)
			require.Contains(t, workspaceLegacy.Permissions(), entities.PermissionWorkspaceRead)
			require.Equal(t, tc.write, workspaceLegacy.HasPermission(entities.PermissionWorkspaceUse))
			metadata.PermissionVersion = 0
			secret.Data[SecretKeyAPITokenMetadata], err = json.Marshal(metadata)
			require.NoError(t, err)

			legacy, err := repo.fromSecret(secret)
			require.NoError(t, err)
			require.Contains(t, legacy.Permissions(), entities.PermissionProfileRead)
			require.Equal(t, tc.token.Scope() == entities.APITokenScopeUser,
				slices.Contains(legacy.Permissions(), entities.PermissionPersonalAPIKeyRead))
			require.Equal(t, tc.token.Scope() == entities.APITokenScopeUser,
				slices.Contains(legacy.Permissions(), entities.PermissionPersonalAPIKeyIssue))

			metadata.PermissionVersion = 1
			secret.Data[SecretKeyAPITokenMetadata], err = json.Marshal(metadata)
			require.NoError(t, err)
			previous, err := repo.fromSecret(secret)
			require.NoError(t, err)
			require.NotContains(t, previous.Permissions(), entities.PermissionProfileRead)
			require.Equal(t, tc.write, previous.HasPermission(entities.PermissionProfileSecretDetach))
			require.Equal(t, tc.write, legacy.HasPermission(entities.PermissionProfileSecretDetach))
			require.Equal(t, tc.token.Scope() == entities.APITokenScopeUser,
				slices.Contains(previous.Permissions(), entities.PermissionPersonalAPIKeyRead))
			require.Equal(t, tc.token.Scope() == entities.APITokenScopeUser,
				slices.Contains(previous.Permissions(), entities.PermissionPersonalAPIKeyIssue))
			require.Equal(t, tc.write, legacy.HasPermission(entities.PermissionProfileUpdate))
			require.Equal(t, tc.write, legacy.HasPermission(entities.PermissionProfileDelete))
			require.Equal(t, tc.write, legacy.HasPermission(entities.PermissionProfileCopy))
			require.NotContains(t, legacy.Permissions(), entities.PermissionProfileTransfer)
		})
	}
}

func TestAPITokenGitHubConnectionPermissionVersion(t *testing.T) {
	repo := NewKubernetesAPITokenRepository(fake.NewSimpleClientset(), "test")
	for _, tc := range []struct {
		name        string
		permissions []entities.Permission
		allowed     []entities.Permission
		denied      []entities.Permission
	}{
		{"read", []entities.Permission{entities.PermissionSessionRead},
			[]entities.Permission{entities.PermissionGitHubListAvailable, entities.PermissionGitHubIdentityList},
			[]entities.Permission{entities.PermissionGitHubIdentityLink, entities.PermissionGitHubIdentityUnlink, entities.PermissionGitHubList}},
		{"create", []entities.Permission{entities.PermissionSessionCreate},
			[]entities.Permission{entities.PermissionGitHubIdentityLink, entities.PermissionGitHubIdentityUnlink},
			[]entities.Permission{entities.PermissionGitHubListAvailable, entities.PermissionGitHubIdentityList, entities.PermissionGitHubCreate}},
		{"explicit admin without a role", []entities.Permission{entities.PermissionAdmin},
			[]entities.Permission{entities.PermissionGitHubCreate, entities.PermissionGitHubAppKeyDelete, entities.PermissionGitHubPrincipalRepair},
			[]entities.Permission{entities.PermissionGitHubListAvailable, entities.PermissionGitHubIdentityUnlink}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			token := entities.NewAPIToken("tok_version", "apt_test_secret", "apt_test", "version test",
				entities.APITokenScopeUser, "alice", "", tc.permissions, nil, "alice")
			secret, err := repo.toSecret(token)
			require.NoError(t, err)
			current, err := repo.fromSecret(secret)
			require.NoError(t, err)
			require.Equal(t, tc.permissions, current.Permissions())
			require.False(t, current.HasLegacyGitHubConnectionPermissions())

			var metadata apiTokenMetadataJSON
			require.NoError(t, json.Unmarshal(secret.Data[SecretKeyAPITokenMetadata], &metadata))
			metadata.PermissionVersion = workspacePermissionVersion
			secret.Data[SecretKeyAPITokenMetadata], err = json.Marshal(metadata)
			require.NoError(t, err)

			legacy, err := repo.fromSecret(secret)
			require.NoError(t, err)
			require.True(t, legacy.HasLegacyGitHubConnectionPermissions())
			for _, operation := range tc.allowed {
				require.Contains(t, legacy.Permissions(), operation)
			}
			for _, operation := range tc.denied {
				require.NotContains(t, legacy.Permissions(), operation)
			}
		})
	}
}

func TestAPITokenSandboxDomainPermissionVersion(t *testing.T) {
	repo := NewKubernetesAPITokenRepository(fake.NewSimpleClientset(), "test")
	permissions := []entities.Permission{
		entities.PermissionSessionRead, entities.PermissionSandboxDomainReplaceIgnored,
	}
	for version := 0; version <= sandboxDomainPermissionVersion; version++ {
		token := entities.NewAPIToken("tok_version", "apt_test_secret", "apt_test", "version test",
			entities.APITokenScopeTeam, "alice", "org/team", permissions, nil, "alice")
		secret, err := repo.toSecret(token)
		require.NoError(t, err)
		var metadata apiTokenMetadataJSON
		require.NoError(t, json.Unmarshal(secret.Data[SecretKeyAPITokenMetadata], &metadata))
		metadata.PermissionVersion = version
		secret.Data[SecretKeyAPITokenMetadata], err = json.Marshal(metadata)
		require.NoError(t, err)

		restored, err := repo.fromSecret(secret)
		require.NoError(t, err)
		require.Equal(t, "org/team", restored.TeamID())
		if version == sandboxDomainPermissionVersion {
			want := entities.InheritLegacyStoragePermissions(entities.InheritLegacyRunnerPermissions(entities.InheritLegacyMembershipPermissions(entities.InheritLegacyTeamPermissions(entities.InheritLegacySharePermissions(entities.InheritLegacyAPITokenPermissions(entities.InheritLegacySessionPoolPermissions(permissions, false), false)), false), false), false))
			want = entities.InheritLegacyGoogleConnectionPermissions(want, false)
			want = entities.InheritLegacySessionSecretPermissions(want, false)
			want = entities.InheritLegacyCredentialPermissions(want, false)
			want = entities.InheritLegacySettingsSecretPermissions(want, false)
			want = entities.InheritLegacySettingsPermissions(want, false)
			want = entities.InheritLegacyUserFilePermissions(want, false)
			want = entities.InheritLegacySandboxPolicyPermissions(want, false)
			want = entities.InheritLegacySlackIdentityPermissions(want, false)
			require.Equal(t, entities.InheritLegacySlackBotPermissions(entities.InheritLegacyNotificationPermissions(entities.InheritLegacyWebhookPermissions(entities.InheritLegacySchedulePermissions(entities.InheritLegacyAntigravityPermissions(entities.InheritLegacyCodexPermissions(entities.InheritLegacyAddonPermissions(entities.InheritLegacySessionManagerPermissions(entities.InheritLegacySessionPermissions(entities.InheritLegacyOneTimeSecretPermissions(want), false), false), false))))), false)), restored.Permissions())
			require.False(t, restored.HasLegacySandboxDomainPermissions())
			continue
		}
		require.True(t, restored.HasLegacySandboxDomainPermissions())
		require.Contains(t, restored.Permissions(), entities.PermissionSandboxDomainReadSession)
		require.Contains(t, restored.Permissions(), entities.PermissionSandboxDomainReadPolicy)
		require.NotContains(t, restored.Permissions(), entities.PermissionSandboxDomainReplaceIgnored)
	}
}

func TestAPITokenSessionSecretPermissionVersion(t *testing.T) {
	repo := NewKubernetesAPITokenRepository(fake.NewSimpleClientset(), "test")
	for _, scope := range []entities.APITokenScope{entities.APITokenScopeUser, entities.APITokenScopeTeam} {
		for mask := 0; mask < 4; mask++ {
			perms := []entities.Permission{entities.PermissionSessionSecretReauthorize}
			if mask&1 != 0 {
				perms = append(perms, entities.PermissionSessionRead)
			}
			if mask&2 != 0 {
				perms = append(perms, entities.PermissionSessionCreate)
			}
			token := entities.NewAPIToken("tok_version", "apt_test_secret", "apt_test", "test", scope, "alice", "", perms, nil, "alice")
			secret, err := repo.toSecret(token)
			require.NoError(t, err)
			var metadata apiTokenMetadataJSON
			require.NoError(t, json.Unmarshal(secret.Data[SecretKeyAPITokenMetadata], &metadata))
			require.GreaterOrEqual(t, metadata.PermissionVersion, 7)
			for version := 0; version <= 8; version++ {
				metadata.PermissionVersion = version
				secret.Data[SecretKeyAPITokenMetadata], err = json.Marshal(metadata)
				require.NoError(t, err)
				got, err := repo.fromSecret(secret)
				require.NoError(t, err)
				require.Equal(t, version < 7, got.HasLegacySessionSecretPermissions())
				require.Equal(t, version < 7 && mask&1 != 0, got.HasPermission(entities.PermissionSessionSecretList))
				require.Equal(t, version < 7 && mask&2 != 0, got.HasPermission(entities.PermissionSessionSecretCreate))
				require.Equal(t, version >= 7 || mask&2 != 0, got.HasPermission(entities.PermissionSessionSecretReauthorize))
			}
		}
	}
}

func TestAPITokenProfilePermissionVersionUnknownDetach(t *testing.T) {
	repo := NewKubernetesAPITokenRepository(fake.NewSimpleClientset(), "test")
	secret, err := repo.toSecret(newTestPersonalToken("reader", "test-read-token"))
	require.NoError(t, err)
	var metadata apiTokenMetadataJSON
	require.NoError(t, json.Unmarshal(secret.Data[SecretKeyAPITokenMetadata], &metadata))
	metadata.Permissions = []string{string(entities.PermissionProfileCopy), string(entities.PermissionProfileSecretDetach)}
	for version := 0; version <= profileSecretDetachPermissionVersion; version++ {
		metadata.PermissionVersion = version
		secret.Data[SecretKeyAPITokenMetadata], err = json.Marshal(metadata)
		require.NoError(t, err)
		restored, err := repo.fromSecret(secret)
		require.NoError(t, err)
		require.True(t, restored.HasPermission(entities.PermissionProfileCopy))
		require.Equal(t, version == profileSecretDetachPermissionVersion, restored.HasPermission(entities.PermissionProfileSecretDetach), "version %d", version)
	}
}

func TestAPITokenCredentialPermissionVersion(t *testing.T) {
	repo := NewKubernetesAPITokenRepository(fake.NewSimpleClientset(), "test")
	for version := 0; version <= 8; version++ {
		for _, legacy := range []entities.Permission{entities.PermissionSessionRead, entities.PermissionSessionCreate, entities.PermissionSessionDelete} {
			for _, embedded := range []bool{true, false} {
				perms := []entities.Permission{legacy}
				if embedded {
					perms = append(perms, entities.CredentialPermissions()...)
				}
				token := entities.NewAPIToken("tok_version", "apt_test_secret", "apt_test", "test", entities.APITokenScopeUser, "alice", "", perms, nil, "alice")
				secret, err := repo.toSecret(token)
				require.NoError(t, err)
				var meta apiTokenMetadataJSON
				require.NoError(t, json.Unmarshal(secret.Data[SecretKeyAPITokenMetadata], &meta))
				require.Equal(t, explicitAPITokenPermissionVersion, meta.PermissionVersion)
				meta.PermissionVersion = version
				secret.Data[SecretKeyAPITokenMetadata], err = json.Marshal(meta)
				require.NoError(t, err)
				restored, err := repo.fromSecret(secret)
				require.NoError(t, err)
				require.Equal(t, version < 8, restored.HasLegacyCredentialPermissions())
				for _, op := range entities.CredentialPermissions() {
					want := embedded
					if version < 8 {
						want = legacy == entities.PermissionSessionCreate
						if op == entities.PermissionCredentialsRead || op == entities.PermissionCredentialsList {
							want = legacy == entities.PermissionSessionRead
						}
					}
					if want {
						require.Contains(t, restored.Permissions(), op)
					} else {
						require.NotContains(t, restored.Permissions(), op)
					}
				}
			}
		}
	}
}

func TestAPITokenSettingsSecretPermissionVersion(t *testing.T) {
	repo := NewKubernetesAPITokenRepository(fake.NewSimpleClientset(), "test")
	for _, scope := range []entities.APITokenScope{entities.APITokenScopeUser, entities.APITokenScopeTeam} {
		for _, legacy := range []entities.Permission{entities.PermissionSessionRead, entities.PermissionSessionCreate, entities.PermissionSessionUpdate} {
			for version := 0; version <= explicitAPITokenPermissionVersion; version++ {
				permissions := []entities.Permission{legacy}
				if version < 9 {
					permissions = append(permissions, entities.SettingsSecretPermissions()...)
				}
				token := entities.NewAPIToken("test", "fixture", "test", "test", scope, "alice", "org/team", permissions, nil, "alice")
				secret, err := repo.toSecret(token)
				require.NoError(t, err)
				var meta apiTokenMetadataJSON
				require.NoError(t, json.Unmarshal(secret.Data[SecretKeyAPITokenMetadata], &meta))
				require.Equal(t, explicitAPITokenPermissionVersion, meta.PermissionVersion)
				meta.PermissionVersion = version
				secret.Data[SecretKeyAPITokenMetadata], err = json.Marshal(meta)
				require.NoError(t, err)
				restored, err := repo.fromSecret(secret)
				require.NoError(t, err)
				require.Equal(t, version < 9, restored.HasLegacySettingsSecretPermissions())
				for _, op := range entities.SettingsSecretPermissions() {
					want := legacy == entities.PermissionSessionCreate
					if op == entities.PermissionSettingsSecretList {
						want = legacy == entities.PermissionSessionRead
					}
					require.Equal(t, version < 9 && want, restored.HasPermission(op), "scope=%s version=%d old=%s op=%s", scope, version, legacy, op)
				}
			}
		}
	}
}

func TestSandboxPolicyPermissionVersion(t *testing.T) {
	repo := NewKubernetesAPITokenRepository(fake.NewSimpleClientset(), "test")
	for _, token := range []*entities.APIToken{newTestPersonalToken("reader", "test-reader"), newTestTeamToken("team", "test-team")} {
		secret, err := repo.toSecret(token)
		require.NoError(t, err)
		var meta apiTokenMetadataJSON
		require.NoError(t, json.Unmarshal(secret.Data[SecretKeyAPITokenMetadata], &meta))
		require.GreaterOrEqual(t, meta.PermissionVersion, 10)
		for _, version := range []int{9, 10} {
			meta.PermissionVersion = version
			secret.Data[SecretKeyAPITokenMetadata], err = json.Marshal(meta)
			require.NoError(t, err)
			restored, err := repo.fromSecret(secret)
			require.NoError(t, err)
			for _, p := range entities.SandboxPolicyV10Permissions() {
				old := entities.PermissionSessionCreate
				if p == entities.PermissionSandboxPolicyRead || p == entities.PermissionSandboxPolicyList {
					old = entities.PermissionSessionRead
				}
				require.Equal(t, version < 10 && token.HasPermission(old), restored.HasPermission(p), string(p))
			}
		}
	}
}

func TestStoragePermissionVersion(t *testing.T) {
	repo := NewKubernetesAPITokenRepository(fake.NewSimpleClientset(), "test")
	secret, err := repo.toSecret(newTestPersonalToken("reader", "test-read-token"))
	require.NoError(t, err)
	var m apiTokenMetadataJSON
	require.NoError(t, json.Unmarshal(secret.Data[SecretKeyAPITokenMetadata], &m))
	require.Equal(t, explicitAPITokenPermissionVersion, m.PermissionVersion)
	for v := 0; v <= 11; v++ {
		m.PermissionVersion = v
		for _, legacy := range []entities.Permission{entities.PermissionSessionRead, entities.PermissionSessionCreate} {
			m.Permissions = []string{string(legacy), string(entities.PermissionStorageDelete), string(entities.PermissionProfileCopy)}
			secret.Data[SecretKeyAPITokenMetadata], err = json.Marshal(m)
			require.NoError(t, err)
			restored, err := repo.fromSecret(secret)
			require.NoError(t, err)
			require.Contains(t, restored.Permissions(), entities.PermissionProfileCopy)
			require.Equal(t, v < 11 && legacy == entities.PermissionSessionRead, restored.HasPermission(entities.PermissionStorageFileRead))
			require.Equal(t, v < 11 && legacy == entities.PermissionSessionCreate, restored.HasPermission(entities.PermissionStorageAttach))
			require.Equal(t, v == 11 || legacy == entities.PermissionSessionCreate, restored.HasPermission(entities.PermissionStorageDelete))
		}
	}
}

func TestAPITokenUserFilePermissionVersion(t *testing.T) {
	repo := NewKubernetesAPITokenRepository(fake.NewSimpleClientset(), "test")
	for _, scope := range []entities.APITokenScope{entities.APITokenScopeUser, entities.APITokenScopeTeam} {
		token := entities.NewAPIToken("test", "fixture", "test", "test", scope, "alice", "team", []entities.Permission{entities.PermissionSessionRead}, nil, "alice")
		secret, err := repo.toSecret(token)
		require.NoError(t, err)
		var meta apiTokenMetadataJSON
		require.NoError(t, json.Unmarshal(secret.Data[SecretKeyAPITokenMetadata], &meta))
		require.Equal(t, explicitAPITokenPermissionVersion, meta.PermissionVersion)
		for v := 0; v <= 12; v++ {
			for mask := 0; mask < 4; mask++ {
				meta.PermissionVersion = v
				meta.Permissions = []string{string(entities.PermissionProfileCopy)}
				if mask&1 != 0 {
					meta.Permissions = append(meta.Permissions, "session:read")
				}
				if mask&2 != 0 {
					meta.Permissions = append(meta.Permissions, "session:create")
				}
				if v < 12 {
					for _, op := range entities.UserFilePermissions() {
						meta.Permissions = append(meta.Permissions, string(op))
					}
				}
				secret.Data[SecretKeyAPITokenMetadata], err = json.Marshal(meta)
				require.NoError(t, err)
				restored, err := repo.fromSecret(secret)
				require.NoError(t, err)
				require.Equal(t, v < 12, restored.HasLegacyUserFilePermissions())
				require.Contains(t, restored.Permissions(), entities.PermissionProfileCopy)
				for _, op := range entities.UserFilePermissions() {
					want := mask&2 != 0
					if op == entities.PermissionUserFileList || op == entities.PermissionUserFileRead {
						want = mask&1 != 0
					}
					require.Equal(t, v < 12 && want, restored.HasPermission(op), "scope=%s version=%d mask=%d op=%s", scope, v, mask, op)
				}
			}
		}
	}
}

func TestAPITokenSandboxDomainInjectedPermissions(t *testing.T) {
	repo := NewKubernetesAPITokenRepository(fake.NewSimpleClientset(), "test")
	reads := []entities.Permission{entities.PermissionSandboxDomainReadSession, entities.PermissionSandboxDomainReadPolicy}
	writes := []entities.Permission{entities.PermissionSandboxDomainReplaceIgnored, entities.PermissionSandboxPolicyTransfer, entities.PermissionSandboxPolicyDelete}
	for version := 0; version <= explicitAPITokenPermissionVersion; version++ {
		for mask := 0; mask < 8; mask++ {
			perms := []entities.Permission{"unknown"}
			if mask&1 != 0 {
				perms = append(perms, entities.PermissionSessionRead)
			}
			if mask&2 != 0 {
				perms = append(perms, entities.PermissionSessionCreate)
			}
			if mask&4 != 0 {
				perms = append(perms, reads...)
				perms = append(perms, writes...)
			}
			token := entities.NewAPIToken("tok_version", "apt_test_secret", "apt_test", "test", entities.APITokenScopeUser, "alice", "", perms, nil, "alice")
			secret, err := repo.toSecret(token)
			require.NoError(t, err)
			var meta apiTokenMetadataJSON
			require.NoError(t, json.Unmarshal(secret.Data[SecretKeyAPITokenMetadata], &meta))
			meta.PermissionVersion = version
			secret.Data[SecretKeyAPITokenMetadata], err = json.Marshal(meta)
			require.NoError(t, err)
			restored, err := repo.fromSecret(secret)
			require.NoError(t, err)
			for i, group := range [][]entities.Permission{reads, writes} {
				want := mask&4 != 0
				if version < sandboxDomainPermissionVersion {
					want = mask&(1<<i) != 0
				}
				for _, perm := range group {
					require.Equal(t, want, slices.Contains(restored.Permissions(), perm), "version=%d mask=%d permission=%s", version, mask, perm)
				}
			}
		}
	}
}

func TestSlackIdentityPermissionVersion(t *testing.T) {
	repo := NewKubernetesAPITokenRepository(fake.NewSimpleClientset(), "test")
	secret, err := repo.toSecret(newTestPersonalToken("reader", "test-reader"))
	require.NoError(t, err)
	var meta apiTokenMetadataJSON
	require.NoError(t, json.Unmarshal(secret.Data[SecretKeyAPITokenMetadata], &meta))
	require.GreaterOrEqual(t, meta.PermissionVersion, 13)
	for _, version := range []int{0, 11, 12, 13} {
		for _, legacy := range []entities.Permission{entities.PermissionSessionRead, entities.PermissionSessionCreate} {
			meta.PermissionVersion = version
			meta.Permissions = []string{string(legacy)}
			if version < 13 {
				for _, p := range entities.SlackIdentityPermissions() {
					meta.Permissions = append(meta.Permissions, string(p))
				}
			}
			secret.Data[SecretKeyAPITokenMetadata], err = json.Marshal(meta)
			require.NoError(t, err)
			restored, err := repo.fromSecret(secret)
			require.NoError(t, err)
			for _, op := range entities.SlackIdentityPermissions() {
				require.Equal(t, version < 13 && ((legacy == entities.PermissionSessionRead) == (op == entities.PermissionSlackIdentityRead)), restored.HasPermission(op))
			}
		}
	}
}

func TestTeamPermissionVersion(t *testing.T) {
	repo := NewKubernetesAPITokenRepository(fake.NewSimpleClientset(), "test")
	secret, err := repo.toSecret(newTestPersonalToken("reader", "test-read-token"))
	require.NoError(t, err)
	var meta apiTokenMetadataJSON
	require.NoError(t, json.Unmarshal(secret.Data[SecretKeyAPITokenMetadata], &meta))
	require.Equal(t, explicitAPITokenPermissionVersion, meta.PermissionVersion)
	for v := 0; v <= 14; v++ {
		meta.PermissionVersion = v
		for _, legacy := range []string{"session:read", "session:create", "session:delete"} {
			meta.Permissions = []string{legacy, "team:delete"}
			secret.Data[SecretKeyAPITokenMetadata], err = json.Marshal(meta)
			require.NoError(t, err)
			restored, err := repo.fromSecret(secret)
			require.NoError(t, err)
			for _, op := range entities.TeamPermissions() {
				read := op == entities.PermissionTeamRead || op == entities.PermissionTeamList
				want := v < 14 && (read && legacy == "session:read" || !read && legacy == "session:create") || v == 14 && op == entities.PermissionTeamDelete
				require.Equal(t, want, restored.HasPermission(op), "v%d %s %s", v, legacy, op)
			}
		}
	}
}
func TestAPITokenSharePermissionVersion(t *testing.T) {
	repo := NewKubernetesAPITokenRepository(fake.NewSimpleClientset(), "test")
	secret, err := repo.toSecret(newTestPersonalToken("reader", "test-reader"))
	require.NoError(t, err)
	var meta apiTokenMetadataJSON
	require.NoError(t, json.Unmarshal(secret.Data[SecretKeyAPITokenMetadata], &meta))
	require.Equal(t, explicitAPITokenPermissionVersion, meta.PermissionVersion)
	for _, version := range []int{0, 11, 14, 15} {
		for mask := 0; mask < 4; mask++ {
			meta.PermissionVersion = version
			meta.Permissions = []string{"session:create", "session_profile:copy"}
			if version < 15 {
				meta.Permissions = append(meta.Permissions, "session_share:prompt", "session_share:update")
			}
			if mask&1 != 0 {
				meta.Permissions = append(meta.Permissions, "session:read")
			}
			if mask&2 != 0 {
				meta.Permissions = append(meta.Permissions, "session:update")
			}
			secret.Data[SecretKeyAPITokenMetadata], err = json.Marshal(meta)
			require.NoError(t, err)
			token, err := repo.fromSecret(secret)
			require.NoError(t, err)
			require.Contains(t, token.Permissions(), entities.PermissionProfileCopy)
			require.Equal(t, version < 15, token.HasLegacySharePermissions())
			require.Equal(t, version < 15, token.HasPermission(entities.PermissionShareRead))
			require.Equal(t, version < 15 && mask&1 != 0, token.HasPermission(entities.PermissionShareView))
			require.Equal(t, version < 15 && mask == 3, token.HasPermission(entities.PermissionSharePrompt))
			for _, p := range []entities.Permission{entities.PermissionShareCreate, entities.PermissionShareUpdate, entities.PermissionShareRevoke} {
				require.Equal(t, version < 15 && mask&2 != 0, token.HasPermission(p))
			}
		}
	}
}

func TestLocalUserPermissionVersion(t *testing.T) {
	r := NewKubernetesAPITokenRepository(fake.NewSimpleClientset(), "test")
	s, err := r.toSecret(newTestPersonalToken("user", "fixture-user"))
	require.NoError(t, err)
	var meta apiTokenMetadataJSON
	require.NoError(t, json.Unmarshal(s.Data[SecretKeyAPITokenMetadata], &meta))
	require.Equal(t, explicitAPITokenPermissionVersion, meta.PermissionVersion)
	for v := 0; v <= 16; v++ {
		meta.PermissionVersion = v
		meta.Permissions = []string{"admin", "session:create", "session:read"}
		if v < 16 {
			for _, p := range entities.LocalUserPermissions() {
				meta.Permissions = append(meta.Permissions, string(p))
			}
		}
		s.Data[SecretKeyAPITokenMetadata], err = json.Marshal(meta)
		require.NoError(t, err)
		tok, err := r.fromSecret(s)
		require.NoError(t, err)
		require.Equal(t, v < 16, tok.HasLegacyLocalUserPermissions())
		for _, p := range entities.LocalUserPermissions() {
			require.NotContains(t, tok.Permissions(), p)
		}
	}
}
func TestGoogleConnectionPermissionVersion(t *testing.T) {
	repo := NewKubernetesAPITokenRepository(fake.NewSimpleClientset(), "test")
	secret, err := repo.toSecret(newTestPersonalToken("google", "fixture-google"))
	require.NoError(t, err)
	var meta apiTokenMetadataJSON
	require.NoError(t, json.Unmarshal(secret.Data[SecretKeyAPITokenMetadata], &meta))
	require.GreaterOrEqual(t, meta.PermissionVersion, 17)
	ops := entities.InheritLegacyGoogleConnectionPermissions(nil, true)
	require.Len(t, ops, 12)
	for version := 0; version <= 17; version++ {
		for mask := 0; mask < 16; mask++ {
			meta.PermissionVersion = version
			meta.Permissions = []string{"unknown", "*"}
			for i, p := range []entities.Permission{entities.PermissionSessionRead, entities.PermissionSessionCreate, entities.PermissionAdmin} {
				if mask&(1<<i) != 0 {
					meta.Permissions = append(meta.Permissions, string(p))
				}
			}
			if mask&8 != 0 {
				for _, p := range ops {
					meta.Permissions = append(meta.Permissions, string(p))
				}
			}
			secret.Data[SecretKeyAPITokenMetadata], err = json.Marshal(meta)
			require.NoError(t, err)
			tok, err := repo.fromSecret(secret)
			require.NoError(t, err)
			require.Equal(t, version < 17, tok.HasLegacyGoogleConnectionPermissions())
			for _, p := range ops {
				want := mask&8 != 0
				if version < 17 {
					want = slices.Contains(meta.Permissions, string(entities.GoogleConnectionLegacyPermission(p)))
				}
				require.Equal(t, want, tok.HasPermission(p), "v%d mask=%d %s", version, mask, p)
			}
		}
	}
}

func TestAPITokenManagementVersion(t *testing.T) {
	repo := NewKubernetesAPITokenRepository(fake.NewSimpleClientset(), "test")
	secret, err := repo.toSecret(newTestPersonalToken("caller", "fixture-token"))
	require.NoError(t, err)
	var m apiTokenMetadataJSON
	require.NoError(t, json.Unmarshal(secret.Data[SecretKeyAPITokenMetadata], &m))
	require.Equal(t, explicitAPITokenPermissionVersion, m.PermissionVersion)
	for v := 0; v <= 18; v++ {
		m.PermissionVersion = v
		for _, scope := range []string{"user", "team"} {
			m.Scope = scope
			m.TeamID = ""
			if scope == "team" {
				m.TeamID = "org/team"
			}
			for _, legacy := range []string{"session:read", "session:create", "session:delete", "admin"} {
				m.Permissions = []string{legacy, "api_token:revoke"}
				secret.Data[SecretKeyAPITokenMetadata], err = json.Marshal(m)
				require.NoError(t, err)
				restored, err := repo.fromSecret(secret)
				require.NoError(t, err)
				require.Equal(t, v < 18, restored.HasLegacyAPITokenPermissions())
				for _, op := range entities.APITokenPermissions() {
					want := v == 18 && op == entities.PermissionAPITokenRevoke
					if v < 18 {
						switch op {
						case entities.PermissionAPITokenIssue:
							want = legacy == "session:create"
						case entities.PermissionAPITokenList, entities.PermissionAPITokenRead, entities.PermissionAPITokenRevoke:
							want = legacy == "session:read"
						}
					}
					require.Equal(t, want, restored.HasPermission(op), "v%d %s %s %s", v, scope, legacy, op)
				}
			}
		}
	}
}

func TestOneTimeSecretPermissionVersions(t *testing.T) {
	repo := NewKubernetesAPITokenRepository(fake.NewSimpleClientset(), "test")
	secret, err := repo.toSecret(newTestPersonalToken("reader", "test-reader"))
	require.NoError(t, err)
	var meta apiTokenMetadataJSON
	require.NoError(t, json.Unmarshal(secret.Data[SecretKeyAPITokenMetadata], &meta))
	require.GreaterOrEqual(t, meta.PermissionVersion, 19)
	for _, scope := range []entities.APITokenScope{entities.APITokenScopeTeam, entities.APITokenScopeUser} {
		meta.Scope = string(scope)
		for version := 0; version <= 19; version++ {
			meta.PermissionVersion = version
			for mask := 0; mask < 32; mask++ {
				meta.Permissions = nil
				for i, p := range append(entities.SessionSecretPermissions(), entities.PermissionSessionRead, entities.PermissionSessionCreate) {
					if mask&(1<<i) != 0 {
						meta.Permissions = append(meta.Permissions, string(p))
					}
				}
				if version < 19 {
					for _, op := range entities.OneTimeSecretPermissions() {
						meta.Permissions = append(meta.Permissions, string(op))
					}
				}
				secret.Data[SecretKeyAPITokenMetadata], err = json.Marshal(meta)
				require.NoError(t, err)
				got, err := repo.fromSecret(secret)
				require.NoError(t, err)
				for i, op := range entities.OneTimeSecretPermissions() {
					want := version < 19 && mask&(1<<i) != 0
					if version < 7 {
						want = mask&16 != 0
						if i == 0 {
							want = mask&8 != 0
						}
					}
					require.Equal(t, want, got.HasPermission(op), "scope=%s version=%d mask=%d op=%s", scope, version, mask, op)
				}
			}
		}
	}
}

func TestCodexAuthPermissionVersion(t *testing.T) {
	admin := entities.NewAPIToken("admin", "test-value", "test-val", "test", entities.APITokenScopeUser, "alice", "", []entities.Permission{entities.PermissionAdmin}, nil, "alice")
	for _, op := range entities.CodexPermissions() {
		require.False(t, admin.HasPermission(op))
	}
	repo := NewKubernetesAPITokenRepository(fake.NewSimpleClientset(), "test")
	secret, err := repo.toSecret(newTestPersonalToken("reader", "codex-reader"))
	require.NoError(t, err)
	var meta apiTokenMetadataJSON
	require.NoError(t, json.Unmarshal(secret.Data[SecretKeyAPITokenMetadata], &meta))
	require.Equal(t, explicitAPITokenPermissionVersion, meta.PermissionVersion)
	for _, v := range []int{0, 7, 8, 17, 18, 19, 20} {
		for mask := 0; mask < 8; mask++ {
			meta.PermissionVersion = v
			meta.Permissions = []string{"session_profile:copy"}
			if v < 20 {
				for _, p := range entities.CodexPermissions() {
					meta.Permissions = append(meta.Permissions, string(p))
				}
			}
			for i, p := range []string{"session:read", "session:create", "credentials:write"} {
				if mask&(1<<i) != 0 {
					meta.Permissions = append(meta.Permissions, p)
				}
			}
			secret.Data[SecretKeyAPITokenMetadata], err = json.Marshal(meta)
			require.NoError(t, err)
			token, err := repo.fromSecret(secret)
			require.NoError(t, err)
			require.Equal(t, v < 20, token.HasLegacyCodexPermissions())
			require.True(t, token.HasPermission(entities.PermissionProfileCopy))
			require.Equal(t, v < 20 && mask&1 != 0, token.HasPermission(entities.PermissionCodexConfig))
			require.Equal(t, v < 20 && ((v < 8 && mask&2 != 0) || (v >= 8 && mask&4 != 0)), token.HasPermission(entities.PermissionCodexCreate), "v%d mask%d", v, mask)
			for _, p := range []entities.Permission{entities.PermissionCodexRead, entities.PermissionCodexCancel, entities.PermissionCodexExchange} {
				require.Equal(t, v < 20 && mask&2 != 0, token.HasPermission(p))
			}
		}
	}
}

func TestAntigravityAuthPermissionVersion(t *testing.T) {
	admin := entities.NewAPIToken("admin", "test-value", "test-val", "test", entities.APITokenScopeUser, "alice", "", []entities.Permission{entities.PermissionAdmin}, nil, "alice")
	for _, op := range entities.AntigravityPermissions() {
		require.False(t, admin.HasPermission(op))
	}
	repo := NewKubernetesAPITokenRepository(fake.NewSimpleClientset(), "test")
	secret, err := repo.toSecret(newTestPersonalToken("reader", "antigravity-reader"))
	require.NoError(t, err)
	var meta apiTokenMetadataJSON
	require.NoError(t, json.Unmarshal(secret.Data[SecretKeyAPITokenMetadata], &meta))
	require.Equal(t, explicitAPITokenPermissionVersion, meta.PermissionVersion)
	for _, v := range []int{0, 7, 8, 17, 18, 19, 20, 21} {
		for mask := 0; mask < 8; mask++ {
			meta.PermissionVersion = v
			meta.Permissions = []string{"session_profile:copy"}
			if v < 21 {
				for _, p := range entities.AntigravityPermissions() {
					meta.Permissions = append(meta.Permissions, string(p))
				}
			}
			for i, p := range []string{"session:read", "session:create", "credentials:write"} {
				if mask&(1<<i) != 0 {
					meta.Permissions = append(meta.Permissions, p)
				}
			}
			secret.Data[SecretKeyAPITokenMetadata], err = json.Marshal(meta)
			require.NoError(t, err)
			token, err := repo.fromSecret(secret)
			require.NoError(t, err)
			require.Equal(t, v < 21, token.HasLegacyAntigravityPermissions())
			require.True(t, token.HasPermission(entities.PermissionProfileCopy))
			require.Equal(t, v < 21 && mask&1 != 0, token.HasPermission(entities.PermissionAntigravityConfig))
			require.Equal(t, v < 21 && ((v < 8 && mask&2 != 0) || (v >= 8 && mask&4 != 0)), token.HasPermission(entities.PermissionAntigravityCreate), "v%d mask%d", v, mask)
			for _, p := range []entities.Permission{entities.PermissionAntigravityRead, entities.PermissionAntigravityCancel, entities.PermissionAntigravityInput} {
				require.Equal(t, v < 21 && mask&2 != 0, token.HasPermission(p))
			}
		}
	}
}
func TestAddonPermissionVersion(t *testing.T) {
	r := NewKubernetesAPITokenRepository(fake.NewSimpleClientset(), "test")
	s, err := r.toSecret(newTestPersonalToken("addon", "fixture-addon"))
	require.NoError(t, err)
	var m apiTokenMetadataJSON
	require.NoError(t, json.Unmarshal(s.Data[SecretKeyAPITokenMetadata], &m))
	require.GreaterOrEqual(t, m.PermissionVersion, 22)
	legacy := []entities.Permission{entities.PermissionSessionRead, entities.PermissionSessionCreate, entities.PermissionSessionUpdate, entities.PermissionSessionDelete, entities.PermissionAdmin}
	for v := 0; v <= 22; v++ {
		for mask := 0; mask < 64; mask++ {
			m.PermissionVersion = v
			m.Permissions = []string{"unknown", "*"}
			for i, p := range legacy {
				if mask&(1<<i) != 0 {
					m.Permissions = append(m.Permissions, string(p))
				}
			}
			if mask&32 != 0 {
				for _, p := range entities.AddonPermissions() {
					m.Permissions = append(m.Permissions, string(p))
				}
			}
			s.Data[SecretKeyAPITokenMetadata], err = json.Marshal(m)
			require.NoError(t, err)
			tok, err := r.fromSecret(s)
			require.NoError(t, err)
			require.Equal(t, v < 22, tok.HasLegacyAddonPermissions())
			for _, p := range entities.AddonPermissions() {
				bit := 16
				switch p {
				case entities.PermissionTeamAddonList, entities.PermissionAddonCatalogList, entities.PermissionAddonExecute:
					bit = 1
				case entities.PermissionTeamAddonCreate, entities.PermissionTeamAddonDiscover:
					bit = 2
				case entities.PermissionTeamAddonUpdate:
					bit = 4
				case entities.PermissionTeamAddonDelete:
					bit = 8
				case entities.PermissionTeamAddonApprove:
					bit = 6
				}
				if v >= 22 {
					bit = 32
				}
				require.Equal(t, mask&bit != 0, tok.HasPermission(p), "v%d mask %d operation %s", v, mask, p)
			}
		}
	}
}

func TestMemoryPermissionVersion(t *testing.T) {
	repo := NewKubernetesAPITokenRepository(fake.NewSimpleClientset(), "test")
	secret, err := repo.toSecret(newTestPersonalToken("memory", "test-memory"))
	require.NoError(t, err)
	var meta apiTokenMetadataJSON
	require.NoError(t, json.Unmarshal(secret.Data[SecretKeyAPITokenMetadata], &meta))
	require.Equal(t, explicitAPITokenPermissionVersion, meta.PermissionVersion)
	for v := 0; v <= 23; v++ {
		for _, explicit := range []bool{false, true} {
			meta.PermissionVersion = v
			meta.Permissions = []string{"session:read", "session:create", "session:update", "session:delete", string(entities.PermissionAdmin), "session_profile:copy"}
			if explicit {
				for _, op := range entities.MemoryPermissions() {
					meta.Permissions = append(meta.Permissions, string(op))
				}
			}
			secret.Data[SecretKeyAPITokenMetadata], err = json.Marshal(meta)
			require.NoError(t, err)
			token, err := repo.fromSecret(secret)
			require.NoError(t, err)
			require.Contains(t, token.Permissions(), entities.PermissionProfileCopy)
			for _, op := range entities.MemoryPermissions() {
				require.Equal(t, v == 23 && explicit, token.HasPermission(op), "v%d %s", v, op)
			}
		}
	}
}

func TestMembershipPermissionVersion(t *testing.T) {
	repo := NewKubernetesAPITokenRepository(fake.NewSimpleClientset(), "test")
	secret, err := repo.toSecret(newTestPersonalToken("reader", "membership-fixture"))
	require.NoError(t, err)
	var meta apiTokenMetadataJSON
	require.NoError(t, json.Unmarshal(secret.Data[SecretKeyAPITokenMetadata], &meta))
	require.GreaterOrEqual(t, meta.PermissionVersion, 26)
	for _, scope := range []string{"team", "user"} {
		meta.Scope = scope
		for version := 0; version <= 26; version++ {
			meta.PermissionVersion = version
			for mask := 0; mask < 8; mask++ {
				meta.Permissions = nil
				if mask&1 != 0 {
					meta.Permissions = append(meta.Permissions, "session:read")
				}
				if mask&2 != 0 {
					meta.Permissions = append(meta.Permissions, "session:create")
				}
				if mask&4 != 0 {
					for _, op := range entities.MembershipPermissions() {
						meta.Permissions = append(meta.Permissions, string(op))
					}
				}
				secret.Data[SecretKeyAPITokenMetadata], err = json.Marshal(meta)
				require.NoError(t, err)
				token, err := repo.fromSecret(secret)
				require.NoError(t, err)
				for _, op := range entities.MembershipPermissions() {
					want := mask&4 != 0
					if version < 26 {
						want = op == entities.PermissionMembershipRead && mask&1 != 0 || op == entities.PermissionMembershipSync && mask&2 != 0
					}
					require.Equal(t, want, token.HasPermission(op), "version=%d scope=%s mask=%d permission=%s", version, scope, mask, op)
				}
			}
		}
	}
}

func TestSystemSettingsPermissionVersion(t *testing.T) {
	repo := NewKubernetesAPITokenRepository(fake.NewSimpleClientset(), "test")
	secret, err := repo.toSecret(newTestPersonalToken("settings", "fixture-settings"))
	require.NoError(t, err)
	var meta apiTokenMetadataJSON
	require.NoError(t, json.Unmarshal(secret.Data[SecretKeyAPITokenMetadata], &meta))
	require.Equal(t, explicitAPITokenPermissionVersion, meta.PermissionVersion)
	for version := 0; version <= 26; version++ {
		for mask := 0; mask < 16; mask++ {
			meta.PermissionVersion = version
			meta.Permissions = []string{"session:read", "session:create", "memory:save"}
			if mask&8 != 0 {
				meta.Permissions = append(meta.Permissions, "admin")
			}
			for i, op := range entities.SystemSettingsPermissions() {
				if mask&(1<<i) != 0 {
					meta.Permissions = append(meta.Permissions, string(op))
				}
			}
			secret.Data[SecretKeyAPITokenMetadata], err = json.Marshal(meta)
			require.NoError(t, err)
			token, err := repo.fromSecret(secret)
			require.NoError(t, err)
			for i, op := range entities.SystemSettingsPermissions() {
				require.Equal(t, mask&8 != 0 && (version < 25 || mask&(1<<i) != 0), token.HasPermission(op), "v%d mask=%d %s", version, mask, op)
			}
		}
	}
}

func TestAuditPermissionVersion(t *testing.T) {
	r := NewKubernetesAPITokenRepository(fake.NewSimpleClientset(), "test")
	s, err := r.toSecret(newTestPersonalToken("fixture-audit", "fixture-audit-token"))
	require.NoError(t, err)
	var m apiTokenMetadataJSON
	require.NoError(t, json.Unmarshal(s.Data[SecretKeyAPITokenMetadata], &m))
	require.GreaterOrEqual(t, m.PermissionVersion, 27)
	for v := 0; v <= 27; v++ {
		for mask := 0; mask < 4; mask++ {
			m.PermissionVersion = v
			m.Permissions = []string{"session:read", "session:create", "*"}
			if mask&1 != 0 {
				m.Permissions = append(m.Permissions, "admin")
			}
			if mask&2 != 0 {
				for _, p := range entities.AuditPermissions() {
					m.Permissions = append(m.Permissions, string(p))
				}
			}
			s.Data[SecretKeyAPITokenMetadata], err = json.Marshal(m)
			require.NoError(t, err)
			tok, err := r.fromSecret(s)
			require.NoError(t, err)
			for _, p := range entities.AuditPermissions() {
				want := mask&2 != 0
				if v < 27 {
					want = mask&1 != 0 && p != entities.PermissionAuditRetentionRead && p != entities.PermissionAuditRetentionUpdate
				}
				require.Equal(t, want, tok.HasPermission(p), "v%d %d %s", v, mask, p)
			}
		}
	}
}

func TestAPITokenSettingsPermissionVersion(t *testing.T) {
	repo := NewKubernetesAPITokenRepository(fake.NewSimpleClientset(), "test")
	for _, scope := range []entities.APITokenScope{entities.APITokenScopeUser, entities.APITokenScopeTeam} {
		token := entities.NewAPIToken("test", "fixture", "test", "test", scope, "alice", "team", []entities.Permission{entities.PermissionSessionRead}, nil, "alice")
		secret, err := repo.toSecret(token)
		require.NoError(t, err)
		var meta apiTokenMetadataJSON
		require.NoError(t, json.Unmarshal(secret.Data[SecretKeyAPITokenMetadata], &meta))
		require.Equal(t, explicitAPITokenPermissionVersion, meta.PermissionVersion)
		for v := 0; v <= 28; v++ {
			for mask := 0; mask < 4; mask++ {
				meta.PermissionVersion = v
				meta.Permissions = []string{string(entities.PermissionProfileCopy)}
				if mask&1 != 0 {
					meta.Permissions = append(meta.Permissions, "session:read")
				}
				if mask&2 != 0 {
					meta.Permissions = append(meta.Permissions, "session:create")
				}
				if v < 28 {
					for _, op := range entities.SettingsPermissions() {
						meta.Permissions = append(meta.Permissions, string(op))
					}
				}
				secret.Data[SecretKeyAPITokenMetadata], err = json.Marshal(meta)
				require.NoError(t, err)
				restored, err := repo.fromSecret(secret)
				require.NoError(t, err)
				require.Equal(t, v < 28, restored.HasLegacySettingsPermissions())
				require.Contains(t, restored.Permissions(), entities.PermissionProfileCopy)
				for _, op := range entities.SettingsPermissions() {
					want := mask&2 != 0
					if op == entities.PermissionSettingsList || op == entities.PermissionSettingsRead {
						want = mask&1 != 0
					}
					require.Equal(t, v < 28 && want, restored.HasPermission(op), "scope=%s version=%d mask=%d op=%s", scope, v, mask, op)
				}
			}
		}
	}
}

func TestAPITokenSessionManagerPermissionVersion(t *testing.T) {
	repo := NewKubernetesAPITokenRepository(fake.NewSimpleClientset(), "test")
	for _, scope := range []entities.APITokenScope{entities.APITokenScopeUser, entities.APITokenScopeTeam} {
		token := entities.NewAPIToken("test", "fixture", "test", "test", scope, "alice", "team", []entities.Permission{entities.PermissionSessionRead}, nil, "alice")
		secret, err := repo.toSecret(token)
		require.NoError(t, err)
		var meta apiTokenMetadataJSON
		require.NoError(t, json.Unmarshal(secret.Data[SecretKeyAPITokenMetadata], &meta))
		require.Equal(t, explicitAPITokenPermissionVersion, meta.PermissionVersion)
		for v := 0; v <= 31; v++ {
			for mask := 0; mask < 16; mask++ {
				meta.PermissionVersion = v
				meta.Permissions = []string{string(entities.PermissionProfileCopy)}
				if mask&1 != 0 {
					meta.Permissions = append(meta.Permissions, "session:read")
				}
				if mask&2 != 0 {
					meta.Permissions = append(meta.Permissions, "session:create")
				}
				if mask&4 != 0 {
					meta.Permissions = append(meta.Permissions, "admin")
				}
				if mask&8 != 0 {
					meta.Permissions = append(meta.Permissions, string(entities.PermissionSettingsList))
				}
				if v < 31 {
					for _, op := range entities.SessionManagerPermissions() {
						meta.Permissions = append(meta.Permissions, string(op))
					}
				}
				secret.Data[SecretKeyAPITokenMetadata], err = json.Marshal(meta)
				require.NoError(t, err)
				restored, err := repo.fromSecret(secret)
				require.NoError(t, err)
				require.Equal(t, v < 31, restored.HasLegacySessionManagerPermissions())
				require.Contains(t, restored.Permissions(), entities.PermissionProfileCopy)
				for _, op := range entities.SessionManagerPermissions() {
					want := mask&2 != 0
					switch op {
					case entities.PermissionSessionManagerAvailable:
						want = v < 28 && mask&1 != 0 || v >= 28 && mask&8 != 0
					case entities.PermissionSessionManagerAdminLogs:
						want = mask&4 != 0
					case entities.PermissionSessionManagerLogs, entities.PermissionSessionManagerList, entities.PermissionSessionManagerRead:
						want = mask&1 != 0
					}
					require.Equal(t, v < 31 && want, restored.HasPermission(op), "scope=%s version=%d mask=%d op=%s", scope, v, mask, op)
				}
			}
		}
	}
}

func TestGitHubUsePermissionVersion(t *testing.T) {
	repo := NewKubernetesAPITokenRepository(fake.NewSimpleClientset(), "test")
	for _, token := range []*entities.APIToken{newTestPersonalToken("one", "test-personal"), newTestTeamToken("two", "test-team")} {
		secret, err := repo.toSecret(token)
		require.NoError(t, err)
		var meta apiTokenMetadataJSON
		require.NoError(t, json.Unmarshal(secret.Data[SecretKeyAPITokenMetadata], &meta))
		require.Equal(t, explicitAPITokenPermissionVersion, meta.PermissionVersion)
		for v := 0; v <= explicitAPITokenPermissionVersion; v++ {
			for mask := 0; mask < 4; mask++ {
				meta.PermissionVersion = v
				meta.Permissions = []string{"session:read", "admin", "github_identity:unlink"}
				if mask&1 != 0 {
					meta.Permissions = append(meta.Permissions, "session:create")
				}
				if mask&2 != 0 {
					meta.Permissions = append(meta.Permissions, "github_connection:use")
				}
				secret.Data[SecretKeyAPITokenMetadata], err = json.Marshal(meta)
				require.NoError(t, err)
				result, err := repo.fromSecret(secret)
				require.NoError(t, err)
				require.Equal(t, v < 29 && mask&1 != 0 || v >= 29 && mask&2 != 0, result.HasPermission(entities.PermissionGitHubUse), "version %d mask %d", v, mask)
				require.Equal(t, v >= 4 || mask&1 != 0, result.HasPermission(entities.PermissionGitHubIdentityUnlink))
			}
		}
	}
}

func TestSessionPoolPermissionVersion(t *testing.T) {
	repo := NewKubernetesAPITokenRepository(fake.NewSimpleClientset(), "test")
	secret, err := repo.toSecret(newTestPersonalToken("pool-fixture", "pool-fixture-value"))
	require.NoError(t, err)
	var meta apiTokenMetadataJSON
	require.NoError(t, json.Unmarshal(secret.Data[SecretKeyAPITokenMetadata], &meta))
	require.GreaterOrEqual(t, meta.PermissionVersion, 30)
	for v := 0; v <= explicitAPITokenPermissionVersion; v++ {
		for mask := 0; mask < 8; mask++ {
			meta.PermissionVersion = v
			meta.Permissions = []string{"*"}
			if mask&1 != 0 {
				meta.Permissions = append(meta.Permissions, "session:read")
			}
			if mask&2 != 0 {
				meta.Permissions = append(meta.Permissions, "session:create")
			}
			if mask&4 != 0 {
				meta.Permissions = append(meta.Permissions, "session_pool:delete", "session_pool:capacity")
			}
			secret.Data[SecretKeyAPITokenMetadata], err = json.Marshal(meta)
			require.NoError(t, err)
			restored, err := repo.fromSecret(secret)
			require.NoError(t, err)
			require.Equal(t, v < 30, restored.HasLegacySessionPoolPermissions())
			for _, p := range entities.SessionPoolPermissions() {
				want := mask&4 != 0 && (p == entities.PermissionSessionPoolDelete || p == entities.PermissionSessionPoolCapacity)
				if v < 30 {
					switch p {
					case entities.PermissionSessionPoolAvailable, entities.PermissionSessionPoolCapacity, entities.PermissionSessionPoolList, entities.PermissionSessionPoolBindingList, entities.PermissionSessionPoolSupplierList:
						want = mask&1 != 0
					default:
						want = mask&2 != 0
					}
				}
				require.Equal(t, want, restored.HasPermission(p), "v%d mask=%d permission=%s", v, mask, p)
			}
		}
	}
}

func TestSessionOperationVersion(t *testing.T) {
	repo := NewKubernetesAPITokenRepository(fake.NewSimpleClientset(), "test")
	for _, scope := range []entities.APITokenScope{entities.APITokenScopeUser, entities.APITokenScopeTeam} {
		token := entities.NewAPIToken("test", "fixture", "test", "test", scope, "alice", "team", nil, nil, "alice")
		secret, err := repo.toSecret(token)
		require.NoError(t, err)
		var meta apiTokenMetadataJSON
		require.NoError(t, json.Unmarshal(secret.Data[SecretKeyAPITokenMetadata], &meta))
		require.Equal(t, explicitAPITokenPermissionVersion, meta.PermissionVersion)
		for v := 0; v <= explicitAPITokenPermissionVersion; v++ {
			for mask := 0; mask < 16; mask++ {
				meta.PermissionVersion = v
				meta.Permissions = []string{"session:update", "session:delete"}
				for i, p := range []string{"session:create", "session:read", "admin", "session:start"} {
					if mask&(1<<i) != 0 {
						meta.Permissions = append(meta.Permissions, p)
					}
				}
				secret.Data[SecretKeyAPITokenMetadata], err = json.Marshal(meta)
				require.NoError(t, err)
				result, err := repo.fromSecret(secret)
				require.NoError(t, err)
				for op, want := range map[entities.Permission]bool{entities.PermissionSessionStart: v < 34 && mask&1 != 0 || v >= 34 && mask&8 != 0, entities.PermissionSessionList: v < 34, entities.PermissionSessionTerminate: v < 34, entities.PermissionSessionACPPrompt: v < 34 && mask&2 != 0, entities.PermissionSessionAdminUsage: v < 34 && mask&4 != 0} {
					require.Equal(t, want, result.HasPermission(op), "version %d mask %d op %s", v, mask, op)
				}
			}
		}
	}
}

func TestRunnerPermissionVersion(t *testing.T) {
	repo := NewKubernetesAPITokenRepository(fake.NewSimpleClientset(), "test")
	secret, err := repo.toSecret(newTestPersonalToken("runner", "fixture-runner"))
	require.NoError(t, err)
	var m apiTokenMetadataJSON
	require.NoError(t, json.Unmarshal(secret.Data[SecretKeyAPITokenMetadata], &m))
	require.GreaterOrEqual(t, m.PermissionVersion, 32)
	for v := 0; v <= 32; v++ {
		for mask := 0; mask < 64; mask++ {
			m.PermissionVersion = v
			m.Permissions = nil
			for i, p := range append(entities.RunnerPermissions(), entities.PermissionSessionRead, entities.PermissionAdmin) {
				if mask&(1<<i) != 0 {
					m.Permissions = append(m.Permissions, string(p))
				}
			}
			secret.Data[SecretKeyAPITokenMetadata], err = json.Marshal(m)
			require.NoError(t, err)
			tok, err := repo.fromSecret(secret)
			require.NoError(t, err)
			for i, p := range entities.RunnerPermissions() {
				want := mask&(1<<i) != 0 && (i == 0 || mask&32 != 0)
				if v < 32 {
					want = i == 0 && mask&16 != 0 || i != 0 && mask&32 != 0
				}
				require.Equal(t, want, tok.HasPermission(p), "v%d mask=%d %s", v, mask, p)
			}
		}
	}
}

func TestSchedulePermissionVersion(t *testing.T) {
	repo := NewKubernetesAPITokenRepository(fake.NewSimpleClientset(), "test")
	secret, err := repo.toSecret(newTestPersonalToken("schedule", "schedule-fixture"))
	require.NoError(t, err)
	var m apiTokenMetadataJSON
	require.NoError(t, json.Unmarshal(secret.Data[SecretKeyAPITokenMetadata], &m))
	require.GreaterOrEqual(t, m.PermissionVersion, 36)
	for _, scope := range []string{"user", "team"} {
		m.Scope = scope
		for v := 0; v <= 36; v++ {
			m.PermissionVersion = v
			for _, p := range append(entities.SchedulePermissions(), entities.PermissionSessionCreate, entities.PermissionSessionRead, entities.PermissionAdmin) {
				m.Permissions = []string{string(p)}
				secret.Data[SecretKeyAPITokenMetadata], err = json.Marshal(m)
				require.NoError(t, err)
				tok, err := repo.fromSecret(secret)
				require.NoError(t, err)
				for _, op := range entities.SchedulePermissions() {
					legacy := op != entities.PermissionScheduleTeamCreate || p == entities.PermissionSessionCreate
					require.Equal(t, (v < 36 && legacy) || (v >= 36 && p == op), tok.HasPermission(op), "v%d %s %s %s", v, scope, p, op)
				}
			}
		}
	}
}

func TestWebhookPermissionVersion(t *testing.T) {
	repo := NewKubernetesAPITokenRepository(fake.NewSimpleClientset(), "test")
	secret, err := repo.toSecret(newTestPersonalToken("webhook", "webhook-fixture"))
	require.NoError(t, err)
	var m apiTokenMetadataJSON
	require.NoError(t, json.Unmarshal(secret.Data[SecretKeyAPITokenMetadata], &m))
	require.GreaterOrEqual(t, m.PermissionVersion, 37)
	for _, scope := range []string{"user", "team"} {
		m.Scope = scope
		for v := 0; v <= 37; v++ {
			m.PermissionVersion = v
			for _, p := range append(entities.WebhookPermissions(), entities.PermissionSessionCreate, entities.PermissionSessionRead, entities.PermissionAdmin) {
				m.Permissions = []string{string(p)}
				secret.Data[SecretKeyAPITokenMetadata], err = json.Marshal(m)
				require.NoError(t, err)
				tok, err := repo.fromSecret(secret)
				require.NoError(t, err)
				for _, op := range entities.WebhookPermissions() {
					legacy := op != entities.PermissionWebhookTeamCreate && op != entities.PermissionWebhookTransfer || p == entities.PermissionSessionCreate
					require.Equal(t, (v < 37 && legacy) || (v >= 37 && p == op), tok.HasPermission(op), "v%d %s %s %s", v, scope, p, op)
				}
			}
		}
	}
}

func TestNotificationPermissionVersion(t *testing.T) {
	repo := NewKubernetesAPITokenRepository(fake.NewSimpleClientset(), "test")
	secret, err := repo.toSecret(newTestPersonalToken("notification", "fixture-notification"))
	require.NoError(t, err)
	var m apiTokenMetadataJSON
	require.NoError(t, json.Unmarshal(secret.Data[SecretKeyAPITokenMetadata], &m))
	require.GreaterOrEqual(t, m.PermissionVersion, 38)
	for v := 0; v <= 38; v++ {
		for mask := 0; mask < 16; mask++ {
			m.PermissionVersion = v
			m.Permissions = nil
			for i, p := range []string{"session:read", "session:create", "settings:write"} {
				if mask&(1<<i) != 0 {
					m.Permissions = append(m.Permissions, p)
				}
			}
			if mask&8 != 0 {
				for _, p := range entities.NotificationPermissions() {
					m.Permissions = append(m.Permissions, string(p))
				}
			}
			secret.Data[SecretKeyAPITokenMetadata], err = json.Marshal(m)
			require.NoError(t, err)
			tok, err := repo.fromSecret(secret)
			require.NoError(t, err)
			for i, p := range entities.NotificationPermissions() {
				want := mask&8 != 0
				if v < 38 {
					want = i < 6 && mask&1 != 0 || i == 6 && (v < 28 && mask&2 != 0 || v >= 28 && mask&4 != 0)
				}
				require.Equal(t, want, tok.HasPermission(p), "v%d mask=%d %s", v, mask, p)
			}
		}
	}
}
func TestSlackBotPermissionVersion(t *testing.T) {
	repo := NewKubernetesAPITokenRepository(fake.NewSimpleClientset(), "test")
	secret, err := repo.toSecret(newTestPersonalToken("slackbot", "slackbot-fixture"))
	require.NoError(t, err)
	var m apiTokenMetadataJSON
	require.NoError(t, json.Unmarshal(secret.Data[SecretKeyAPITokenMetadata], &m))
	require.GreaterOrEqual(t, m.PermissionVersion, 39)
	for _, scope := range []string{"user", "team"} {
		m.Scope = scope
		for v := 0; v <= 39; v++ {
			m.PermissionVersion = v
			for _, p := range append(entities.SlackBotPermissions(), entities.PermissionSessionCreate, entities.PermissionSessionRead, entities.PermissionAdmin) {
				m.Permissions = []string{string(p)}
				secret.Data[SecretKeyAPITokenMetadata], err = json.Marshal(m)
				require.NoError(t, err)
				tok, err := repo.fromSecret(secret)
				require.NoError(t, err)
				for _, op := range entities.SlackBotPermissions() {
					legacy := op != entities.PermissionSlackBotTransfer || p == entities.PermissionSessionCreate
					require.Equal(t, (v < 39 && legacy) || (v >= 39 && p == op), tok.HasPermission(op), "v%d %s %s %s", v, scope, p, op)
				}
			}
		}
	}
}

func TestSlackPostingPermissionVersion(t *testing.T) {
	repo := NewKubernetesAPITokenRepository(fake.NewSimpleClientset(), "test")
	secret, err := repo.toSecret(newTestPersonalToken("posting", "posting-fixture"))
	require.NoError(t, err)
	var m apiTokenMetadataJSON
	require.NoError(t, json.Unmarshal(secret.Data[SecretKeyAPITokenMetadata], &m))
	require.GreaterOrEqual(t, m.PermissionVersion, 40)
	for _, scope := range []string{"personal", "team"} {
		m.Scope = scope
		for _, v := range []int{0, 1, 39, 40} {
			m.PermissionVersion = v
			for _, p := range []entities.Permission{entities.PermissionSessionCreate, entities.PermissionProfileRead, entities.PermissionProfileUpdate, entities.PermissionProfileRollback, entities.PermissionProfileCreate, entities.PermissionAdmin, entities.PermissionSlackPostingConfigure} {
				m.Permissions = []string{string(p)}
				secret.Data[SecretKeyAPITokenMetadata], err = json.Marshal(m)
				require.NoError(t, err)
				restored, err := repo.fromSecret(secret)
				require.NoError(t, err)
				legacy := p == entities.PermissionProfileUpdate || p == entities.PermissionProfileCreate || p == entities.PermissionProfileRollback || v == 0 && p == entities.PermissionSessionCreate
				require.Equal(t, v < 40 && legacy || v >= 40 && p == entities.PermissionSlackPostingConfigure, restored.HasPermission(entities.PermissionSlackPostingConfigure), "v%d %s %s", v, scope, p)
			}
		}
	}
}
