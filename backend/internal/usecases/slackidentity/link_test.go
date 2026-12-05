package slackidentity

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
)

type memorySettingsRepository struct{ rows map[string]*entities.Settings }

func (r *memorySettingsRepository) Save(_ context.Context, settings *entities.Settings) error {
	r.rows[settings.Name()] = settings
	return nil
}
func (r *memorySettingsRepository) FindByName(_ context.Context, name string) (*entities.Settings, error) {
	settings := r.rows[name]
	if settings == nil {
		return nil, fmt.Errorf("not found")
	}
	return settings, nil
}
func (r *memorySettingsRepository) Delete(_ context.Context, name string) error {
	delete(r.rows, name)
	return nil
}
func (r *memorySettingsRepository) Exists(_ context.Context, name string) (bool, error) {
	return r.rows[name] != nil, nil
}
func (r *memorySettingsRepository) List(_ context.Context) ([]*entities.Settings, error) {
	result := make([]*entities.Settings, 0, len(r.rows))
	for _, settings := range r.rows {
		result = append(result, settings)
	}
	return result, nil
}

func TestCompleteBindsSlackEventMemberAndConsumesCode(t *testing.T) {
	display, normalized, lookup, err := NewCode()
	require.NoError(t, err)
	settings := entities.NewSettings("ccplant-user")
	settings.SetSlackChallenge(&entities.SlackIdentityChallenge{
		Lookup: lookup, WorkspaceID: "T1", Salt: "salt",
		Hash:      Digest(settings.Name(), "T1", "salt", normalized),
		ExpiresAt: time.Now().Add(time.Minute), AttemptsRemaining: 5,
	})
	repo := &memorySettingsRepository{rows: map[string]*entities.Settings{settings.Name(): settings}}

	owner, err := Complete(context.Background(), repo, "T1", "U_FROM_SLACK", display)
	require.NoError(t, err)
	require.Equal(t, settings.Name(), owner)
	require.Equal(t, "U_FROM_SLACK", settings.SlackIdentity().MemberID)
	require.Equal(t, "dm_verified", settings.SlackIdentity().Assurance)
	require.True(t, settings.SlackHomeChannelEnabled())
	require.Nil(t, settings.SlackChallenge())

	_, err = Complete(context.Background(), repo, "T1", "U_OTHER", display)
	require.ErrorIs(t, err, ErrInvalidCode)
}

func TestCompleteRejectsWorkspaceOutsideAuthenticatedEvent(t *testing.T) {
	display, normalized, lookup, err := NewCode()
	require.NoError(t, err)
	settings := entities.NewSettings("ccplant-user")
	settings.SetSlackChallenge(&entities.SlackIdentityChallenge{
		Lookup: lookup, WorkspaceID: "T1", Salt: "salt",
		Hash:      Digest(settings.Name(), "T1", "salt", normalized),
		ExpiresAt: time.Now().Add(time.Minute), AttemptsRemaining: 5,
	})
	repo := &memorySettingsRepository{rows: map[string]*entities.Settings{settings.Name(): settings}}

	_, err = Complete(context.Background(), repo, "T2", "U1", display)
	require.ErrorIs(t, err, ErrInvalidCode)
	require.Nil(t, settings.SlackIdentity())
}
