package notification

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"github.com/takutakahashi/agentapi-proxy/pkg/auth"
)

var ErrStale = errors.New("invalid or stale notification target")

// A nil edit reads a snapshot. Otherwise the store commits against exactly
// the revision passed to edit, without rebasing a failed write.
type Store interface {
	Subscriptions(context.Context, string, func([]Subscription) ([]Subscription, error)) ([]Subscription, string, error)
	History(context.Context, string, func([]NotificationHistory) ([]NotificationHistory, error)) ([]NotificationHistory, error)
}

func (s *Service) SetStore(store Store) { s.store = store }
func digest(value any) string {
	data, err := json.Marshal(value)
	if err != nil {
		return ""
	}
	return fmt.Sprintf("%x", sha256.Sum256(data))
}
func (s *JSONStorage) Subscriptions(ctx context.Context, id string, edit func([]Subscription) ([]Subscription, error)) ([]Subscription, string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	rows, err := s.loadSubscriptions(id)
	if err == nil && edit != nil {
		rows, err = edit(rows)
		if err == nil {
			err = ctx.Err()
		}
		if err == nil {
			err = s.ensureNotificationsDir(id)
		}
		if err == nil {
			err = s.saveSubscriptions(id, rows)
		}
	}
	return rows, digest(rows), err
}
func (s *JSONStorage) History(ctx context.Context, id string, edit func([]NotificationHistory) ([]NotificationHistory, error)) ([]NotificationHistory, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	rows, err := s.loadNotificationHistory(id)
	if err == nil && edit != nil {
		rows, err = edit(rows)
		if err == nil {
			err = ctx.Err()
		}
		if err == nil {
			err = s.ensureNotificationsDir(id)
		}
		if err == nil {
			err = s.saveNotificationHistory(id, rows)
		}
	}
	return rows, err
}
func (s *Service) Subscribe(ctx context.Context, g auth.NotificationGrant[auth.NotificationSubscribe], user *entities.User, endpoint string, keys map[string]string, device *DeviceInfo) (*Subscription, error) {
	id := string(user.ID())
	if !g.Matches(ctx, id, endpoint) || ValidatePushEndpoint(endpoint) != nil {
		return nil, ErrStale
	}
	now := time.Now()
	sub := Subscription{ID: uuid.NewString(), Revision: uuid.NewString(), UserID: id, UserType: string(user.UserType()), Username: id, Type: SubscriptionTypeWebPush, Endpoint: endpoint, Keys: keys, DeviceInfo: device, CreatedAt: now, UpdatedAt: now, Active: true, NotificationTypes: []string{"message", "status_change", "session_update", "error"}}
	_, _, err := s.store.Subscriptions(ctx, id, func(rows []Subscription) ([]Subscription, error) {
		if !g.Matches(ctx, id, endpoint) {
			return nil, ErrStale
		}
		rows = slices.DeleteFunc(rows, func(r Subscription) bool { return r.Type != SubscriptionTypeSlack && r.Endpoint == endpoint })
		return append(rows, sub), nil
	})
	return &sub, err
}
func (s *Service) GetSubscriptions(ctx context.Context, g auth.NotificationGrant[auth.NotificationListSubscriptions], id string) ([]Subscription, error) {
	if !g.Matches(ctx, id, "") {
		return nil, ErrStale
	}
	rows, _, err := s.store.Subscriptions(ctx, id, nil)
	if err != nil {
		return nil, err
	}
	if !g.Matches(ctx, id, "") {
		return nil, ErrStale
	}
	for i := range rows {
		if rows[i].UserID != id {
			return nil, ErrStale
		}
		rows[i].Keys = nil
	}
	return append([]Subscription{}, rows...), nil
}
func (s *Service) DeleteSubscription(ctx context.Context, g auth.NotificationGrant[auth.NotificationUnsubscribe], id, endpoint, expectedID string) error {
	if !g.Matches(ctx, id, endpoint) {
		return ErrStale
	}
	_, _, err := s.store.Subscriptions(ctx, id, func(rows []Subscription) ([]Subscription, error) {
		n := len(rows)
		rows = slices.DeleteFunc(rows, func(r Subscription) bool {
			return r.Type != SubscriptionTypeSlack && r.Endpoint == endpoint && r.UserID == id && (expectedID == "" || expectedID == r.ID)
		})
		if n == len(rows) || !g.Matches(ctx, id, endpoint) {
			return nil, ErrStale
		}
		return rows, nil
	})
	return err
}
func (s *Service) Configure(ctx context.Context, g auth.NotificationGrant[auth.NotificationConfigure], id, slack string, channels []string) error {
	if !g.Matches(ctx, id, "") {
		return ErrStale
	}
	_, _, err := s.store.Subscriptions(ctx, id, func(rows []Subscription) ([]Subscription, error) {
		if !g.Matches(ctx, id, "") {
			return nil, ErrStale
		}
		rows = slices.DeleteFunc(rows, func(r Subscription) bool { return r.Type == SubscriptionTypeSlack })
		now := time.Now()
		for i := range rows {
			rows[i].Revision = uuid.NewString()
			rows[i].UpdatedAt = now
			rows[i].Active = len(channels) == 0 || slices.Contains(channels, "web")
		}
		if slack != "" {
			rows = append(rows, Subscription{ID: uuid.NewString(), Revision: uuid.NewString(), UserID: id, Type: SubscriptionTypeSlack, Endpoint: slack, CreatedAt: now, UpdatedAt: now, Active: len(channels) == 0 || slices.Contains(channels, "slack")})
		}
		return rows, nil
	})
	return err
}
func (s *Service) MarkRead(ctx context.Context, g auth.NotificationGrant[auth.NotificationMarkRead], id, key string) error {
	if !g.Matches(ctx, id, key) || key == "" {
		return ErrStale
	}
	_, err := s.store.History(ctx, id, func(rows []NotificationHistory) ([]NotificationHistory, error) {
		for i, r := range rows {
			if r.ID == key && r.UserID == id && r.Delivered && g.Matches(ctx, id, key) {
				rows[i].Clicked = true
				return rows, nil
			}
		}
		return nil, ErrStale
	})
	return err
}
func (s *Service) GetNotificationHistory(ctx context.Context, g auth.NotificationGrant[auth.NotificationHistory], id string, limit, offset int, filters map[string]string) (*HistoryResponse, error) {
	if !g.Matches(ctx, id, "") {
		return nil, ErrStale
	}
	rows, err := s.store.History(ctx, id, nil)
	if err != nil {
		return nil, err
	}
	if !g.Matches(ctx, id, "") {
		return nil, ErrStale
	}
	for i := range rows {
		if rows[i].UserID != id {
			return nil, ErrStale
		}
		if rows[i].ErrorMessage != nil {
			message := "delivery failed"
			rows[i].ErrorMessage = &message
		}
	}
	page, total, err := filterHistory(rows, limit, offset, filters)
	return &HistoryResponse{Notifications: page, Total: total, HasMore: offset+len(page) < total}, err
}
