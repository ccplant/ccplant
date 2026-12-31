package controllers

import (
	"context"
	"errors"
	"time"

	sessionrunnercore "github.com/takutakahashi/agentapi-proxy/internal/core/sessionrunner"
	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
)

func (c *SettingsController) syncExternalManager(ctx context.Context, manager entities.ExternalSessionManagerEntry) error {
	if c.sessionRunnerStore == nil {
		return nil
	}
	registered, err := c.sessionRunnerStore.GetManager(ctx, manager.ID)
	if err != nil {
		return err
	}
	registered.Name, registered.Labels, registered.Enabled = manager.Name, manager.Labels, true
	return c.sessionRunnerStore.UpdateManager(ctx, registered)
}

func (c *SettingsController) deleteExternalManagerRegistration(ctx context.Context, manager entities.ExternalSessionManagerEntry) error {
	if c.sessionRunnerStore == nil {
		return nil
	}
	suppliers, err := c.sessionRunnerStore.ListPoolSuppliers(ctx)
	if err != nil {
		return err
	}
	for _, supplier := range suppliers {
		if supplier.ManagerID == manager.ID {
			if err := c.sessionRunnerStore.DeletePoolSupplier(ctx, manager.ID, supplier.Pool); err != nil && !errors.Is(err, sessionrunnercore.ErrNotFound) {
				return err
			}
		}
	}
	if err := c.sessionRunnerStore.DeleteManager(ctx, manager.ID); err != nil && !errors.Is(err, sessionrunnercore.ErrNotFound) {
		return err
	}
	return nil
}

func timePtrUnlessZero(value time.Time) *time.Time {
	if value.IsZero() {
		return nil
	}
	return &value
}
