package api_token

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"regexp"
	"slices"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"github.com/takutakahashi/agentapi-proxy/pkg/auth"
	"github.com/takutakahashi/agentapi-proxy/spec"
)

var ErrInvalidRoleCatalog = errors.New("invalid role catalog")
var ErrRoleCatalogConflict = errors.New("role catalog changed")

const MaxRoleCatalogBytes = 128 * 1024

var customRoleID = regexp.MustCompile("^[a-z][a-z0-9]*(-[a-z0-9]+)*$")

type CustomRole struct {
	ID          string                `json:"id"`
	Label       string                `json:"label"`
	Permissions []entities.Permission `json:"permissions"`
	Roles       []string              `json:"roles"`
}

type RoleCatalogDocument struct {
	Revision string       `json:"revision"`
	Roles    []CustomRole `json:"roles"`
}

type RoleCatalogRepository interface {
	Load(context.Context) (RoleCatalogDocument, error)
	Save(context.Context, RoleCatalogDocument) (RoleCatalogDocument, error)
}

// RoleCatalog resolves one persisted snapshot at issuance.
type RoleCatalog struct {
	repo RoleCatalogRepository
}

func NewRoleCatalog(repo RoleCatalogRepository) *RoleCatalog {
	return &RoleCatalog{repo: repo}
}

func (c *RoleCatalog) Load(ctx context.Context) (RoleCatalogDocument, error) {
	doc := RoleCatalogDocument{Revision: "0", Roles: []CustomRole{}}
	if c == nil {
		return doc, nil
	}
	return c.repo.Load(ctx)
}

func (c *RoleCatalog) Save(ctx context.Context, doc RoleCatalogDocument) (RoleCatalogDocument, error) {
	if doc.Revision == "" || doc.Roles == nil {
		return RoleCatalogDocument{}, invalidRole("revision and roles are required")
	}
	if _, err := expandCustomRoles(doc.Roles); err != nil {
		return RoleCatalogDocument{}, err
	}
	doc.Roles = slices.Clone(doc.Roles)
	for i := range doc.Roles {
		role := &doc.Roles[i]
		role.Label = strings.TrimSpace(role.Label)
		role.Roles = appendDistinct([]string{}, role.Roles)
		role.Permissions = appendDistinct([]entities.Permission{}, role.Permissions)
	}
	return c.repo.Save(ctx, doc)
}

func (c *RoleCatalog) Definitions(ctx context.Context) ([]entities.APITokenRoleDefinition, error) {
	doc, err := c.Load(ctx)
	if err != nil {
		return nil, err
	}
	custom, err := expandCustomRoles(doc.Roles)
	if err != nil {
		return nil, err
	}
	definitions := entities.APITokenRoleDefinitions()
	for _, role := range doc.Roles {
		definitions = append(definitions, entities.APITokenRoleDefinition{
			ID: role.ID, Resource: "custom", ResourceLabel: "カスタムロール",
			Label: role.Label, Permissions: custom[role.ID],
		})
	}
	return definitions, nil
}

func (c *RoleCatalog) expand(ctx context.Context, roles []string) ([]entities.Permission, error) {
	var permissions []entities.Permission
	var requestedCustom []string
	for _, id := range roles {
		if grants := entities.APITokenRolePermissions(id); grants != nil {
			permissions = appendDistinct(permissions, grants)
		} else {
			requestedCustom = append(requestedCustom, id)
		}
	}
	if len(requestedCustom) == 0 {
		return permissions, nil
	}
	doc, err := c.Load(ctx)
	if err != nil {
		return nil, err
	}
	custom, err := expandCustomRoles(doc.Roles)
	if err != nil {
		return nil, fmt.Errorf("load custom roles: %w", err)
	}
	for _, id := range requestedCustom {
		grants := custom[id]
		if len(grants) == 0 {
			return nil, ErrUnknownAPITokenRole
		}
		permissions = appendDistinct(permissions, grants)
	}
	return permissions, nil
}

func appendDistinct[T comparable](dst, src []T) []T {
	seen := make(map[T]bool, len(dst)+len(src))
	for _, permission := range dst {
		seen[permission] = true
	}
	for _, permission := range src {
		if !seen[permission] {
			seen[permission] = true
			dst = append(dst, permission)
		}
	}
	return dst
}

func expandCustomRoles(roles []CustomRole) (map[string][]entities.Permission, error) {
	if len(roles) == 0 {
		return nil, nil
	}
	allowed, err := RoleCatalogPermissions()
	if err != nil {
		return nil, err
	}
	if len(roles) > 128 {
		return nil, invalidRole("at most 128 custom roles are supported")
	}
	byID := make(map[string]CustomRole, len(roles))
	for _, role := range roles {
		if len(role.ID) > 64 || !customRoleID.MatchString(role.ID) {
			return nil, invalidRole("invalid role ID %q", role.ID)
		}
		if _, exists := byID[role.ID]; exists || entities.APITokenRolePermissions(role.ID) != nil {
			return nil, invalidRole("role ID %q is already in use", role.ID)
		}
		if label := strings.TrimSpace(role.Label); label == "" || utf8.RuneCountInString(label) > 64 {
			return nil, invalidRole("role %q needs a label of 1 to 64 characters", role.ID)
		}
		for _, permission := range role.Permissions {
			if !slices.Contains(allowed, permission) {
				return nil, invalidRole("role %q contains unknown permission %q", role.ID, permission)
			}
		}
		byID[role.ID] = role
	}

	resolved := make(map[string][]entities.Permission, len(roles))
	visiting := make(map[string]bool, len(roles))
	var resolve func(string) ([]entities.Permission, error)
	resolve = func(id string) ([]entities.Permission, error) {
		if permissions := resolved[id]; permissions != nil {
			return permissions, nil
		}
		if permissions := entities.APITokenRolePermissions(id); permissions != nil {
			return permissions, nil
		}
		role, exists := byID[id]
		if !exists {
			return nil, invalidRole("unknown included role %q", id)
		}
		if visiting[id] {
			return nil, invalidRole("circular role reference at %q", id)
		}
		visiting[id] = true
		permissions := appendDistinct(nil, role.Permissions)
		for _, included := range role.Roles {
			grants, err := resolve(included)
			if err != nil {
				return nil, err
			}
			permissions = appendDistinct(permissions, grants)
		}
		if len(permissions) == 0 {
			return nil, invalidRole("role %q is empty", id)
		}
		visiting[id] = false
		resolved[id] = permissions
		return permissions, nil
	}
	for _, role := range roles {
		if _, err := resolve(role.ID); err != nil {
			return nil, err
		}
	}
	return resolved, nil
}

func invalidRole(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrInvalidRoleCatalog, fmt.Sprintf(format, args...))
}

var loadRoleCatalogPermissions = sync.OnceValues(func() ([]entities.Permission, error) {
	raw, err := fs.ReadFile(spec.FS(), "openapi.json")
	if err != nil {
		return nil, err
	}
	var document struct {
		Components struct {
			Schemas struct {
				CreateAPITokenRequest struct {
					Properties map[string]struct {
						Items struct{ Enum []entities.Permission }
					}
				}
			}
		}
	}
	if err := json.Unmarshal(raw, &document); err != nil {
		return nil, err
	}
	permissions := document.Components.Schemas.CreateAPITokenRequest.Properties["permissions"].Items.Enum
	if len(permissions) == 0 {
		return nil, errors.New("missing API token permission catalog")
	}
	return permissions, nil
})

// RoleCatalogPermissions returns the documented individual token permissions.
func RoleCatalogPermissions() ([]entities.Permission, error) {
	permissions, err := loadRoleCatalogPermissions()
	return slices.Clone(permissions), err
}

// SessionPermissions expands the selected roles and checks the launcher's
// delegation rights. A session scope cannot grant system administration.
func (c *RoleCatalog) SessionPermissions(ctx context.Context, roles []string) ([]entities.Permission, error) {
	if len(roles) == 0 {
		return nil, nil
	}
	if len(roles) > 128 {
		return nil, invalidRole("too many session roles")
	}
	actor, ok := auth.AuthenticatedPrincipalFromContext(ctx)
	if !ok {
		return nil, auth.ErrAPITokenDenied
	}
	return c.sessionGrants(ctx, roles, actor.CanDelegateTokenPermission)
}

// WebhookSessionPermissions resolves roles already validated at profile save
// and pinned by webhook admission. Limit re-expansion (including changes to
// custom roles) to ordinary non-admin permissions, even for an admin owner.
func (c *RoleCatalog) WebhookSessionPermissions(ctx context.Context, roles []string) ([]entities.Permission, error) {
	actor, ok := auth.AuthenticatedPrincipalFromContext(ctx)
	if !ok || actor.StorageIdentity().UserID == "" || len(roles) == 0 || len(roles) > 128 {
		return nil, auth.ErrAPITokenDenied
	}
	id := actor.StorageIdentity().UserID
	baseline := entities.NewUser(entities.UserID(id), entities.UserTypeRegular, id)
	// Match the session CRUD defaults of personal and team broker keys.
	baseline.AddPermission(entities.PermissionSessionUpdate)
	baseline.AddPermission(entities.PermissionSessionDelete)
	return c.sessionGrants(ctx, roles, baseline.TokenDelegationCheck())
}

func (c *RoleCatalog) sessionGrants(ctx context.Context, roles []string, allowed func(entities.Permission) bool) ([]entities.Permission, error) {
	permissions, err := c.expand(ctx, roles)
	if err != nil {
		return nil, err
	}
	for _, permission := range permissions {
		if permission == entities.PermissionAdmin || !allowed(permission) {
			return nil, auth.ErrAPITokenDenied
		}
	}
	return permissions, nil
}
