package auth

import (
	"encoding/json"
	"errors"
	"io/fs"
	"slices"
	"sync"

	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"github.com/takutakahashi/agentapi-proxy/spec"
)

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

// IsSessionPermission recognizes explicit grants without expanding role names.
func IsSessionPermission(id string) bool {
	permissions, err := loadRoleCatalogPermissions()
	return err == nil && id != string(entities.PermissionAdmin) && slices.Contains(permissions, entities.Permission(id))
}
