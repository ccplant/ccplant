package notification

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/takutakahashi/agentapi-proxy/pkg/auth"
)

// Service provides notification functionality
type Service struct {
	preferences        func(context.Context, string) (Preferences, error)
	storage            Storage
	webpush            *WebPushService
	slack              *SlackService // Optional, for Slack DM notifications
	managedWorkspaceID string        // Trusted workspace handled by the external Slack worker
	managedWorkspace   ManagedSlackWorkspaceRepository
	store              Store
	baseURLResolver    func() string
}

var ErrManagedSlackWorkspaceConflict = errors.New("managed Slack workspace conflicts with the registered workspace")

// ManagedSlackWorkspaceRepository persists the workspace authenticated by the
// managed/default Slack worker. Register is immutable: it returns the existing
// workspace when another value was registered first.
type ManagedSlackWorkspaceRepository interface {
	Get(context.Context, auth.ManagedWorkspaceGrant[auth.ManagedWorkspaceRead]) (workspaceID string, found bool, err error)
	Register(context.Context, string, auth.ManagedWorkspaceGrant[auth.ManagedWorkspaceRegister]) (workspaceID string, err error)
}

func (s *Service) SetManagedSlackWorkspaceRepository(repo ManagedSlackWorkspaceRepository) {
	s.managedWorkspace = repo
}

func (s *Service) SetBaseURLResolver(resolver func() string) { s.baseURLResolver = resolver }

func (s *Service) SendSlackIdentityChallenge(memberID, code string) error {
	if s.slack == nil {
		return fmt.Errorf("managed Slack connection is unavailable")
	}
	return s.slack.SendDM(memberID, "Slack member ID の確認", "確認コード: `"+code+"`\nこのコードは10分で期限切れになります。", "", "")
}

func (s *Service) ManagedSlackWorkspaceID(ctx context.Context) (string, error) {
	grant, ok := auth.AuthorizeManagedWorkspace[auth.ManagedWorkspaceRead](ctx, auth.ManagedWorkspaceTarget{})
	if !ok {
		return "", errors.New("managed workspace lookup denied")
	}
	id, err := s.lookupWorkspace(ctx, grant)
	if err != nil {
		return "", err
	}
	if !grant.Matches(ctx, auth.ManagedWorkspaceTarget{}) || !auth.ValidSlackIdentifier(id) {
		return "", errors.New("managed workspace unavailable")
	}
	return id, nil
}
func (s *Service) lookupWorkspace(ctx context.Context, grant auth.ManagedWorkspaceGrant[auth.ManagedWorkspaceRead]) (string, error) {
	if s.managedWorkspaceID != "" {
		return s.managedWorkspaceID, nil
	}
	if s.managedWorkspace != nil {
		workspaceID, found, err := s.managedWorkspace.Get(ctx, grant)
		if err != nil {
			return "", fmt.Errorf("load managed Slack workspace: %w", err)
		}
		if found {
			return workspaceID, nil
		}
	}
	if s.slack == nil {
		return "", fmt.Errorf("managed Slack connection is unavailable")
	}
	return s.slack.WorkspaceID()
}

// RegisterManagedSlackWorkspace records Slack-authenticated evidence from the
// restricted worker surface. An explicit environment setting remains
// authoritative during migration. Persisted registrations are immutable so a
// stale or misconfigured worker cannot silently move existing identities to a
// different Slack workspace.
func (s *Service) RegisterManagedSlackWorkspace(ctx context.Context, workspaceID string) error {
	target := auth.ManagedWorkspaceTarget{Workspace: workspaceID}
	grant, ok := auth.AuthorizeManagedWorkspace[auth.ManagedWorkspaceRegister](ctx, target)
	if !ok {
		return errors.New("managed workspace registration denied")
	}
	if workspaceID == "" {
		return fmt.Errorf("managed Slack workspace ID is required")
	}
	if s.managedWorkspaceID != "" {
		if s.managedWorkspaceID != workspaceID {
			return ErrManagedSlackWorkspaceConflict
		}
		return nil
	}
	if s.managedWorkspace == nil {
		return fmt.Errorf("managed Slack workspace persistence is unavailable")
	}
	registered, err := s.managedWorkspace.Register(ctx, workspaceID, grant)
	if err != nil {
		return fmt.Errorf("register managed Slack workspace: %w", err)
	}
	if registered != workspaceID || !grant.Matches(ctx, target) {
		return ErrManagedSlackWorkspaceConflict
	}
	return nil
}

// NewService creates a new notification service
func NewService(baseDir string) (*Service, error) {
	storage := NewJSONLStorage(baseDir)

	// WebPush service is optional - notifications can be stored without sending
	webpush, _ := NewWebPushService()

	// Slack service is optional - only available when SLACK_BOT_TOKEN is set
	slackSvc, _ := NewSlackService()

	return &Service{
		storage: storage, store: storage,
		webpush:            webpush,
		slack:              slackSvc,
		managedWorkspaceID: strings.TrimSpace(os.Getenv("AGENTAPI_SLACK_MANAGED_WORKSPACE_ID")),
	}, nil
}

func (s *Service) GetStorage() Storage { return s.storage }

type Preferences struct {
	Revision string
	Channels []string
	Slack    string
}

func (s *Service) SetPreferences(reader func(context.Context, string) (Preferences, error)) {
	s.preferences = reader
}
func (p Preferences) allows(sub Subscription) bool {
	if sub.Type == SubscriptionTypeSlack {
		return p.Slack != "" && p.Slack == sub.Endpoint && (len(p.Channels) == 0 || slices.Contains(p.Channels, "slack"))
	}
	return len(p.Channels) == 0 || slices.Contains(p.Channels, "web")
}

type deliveryGrant struct {
	preferences            Preferences
	ctx                    context.Context
	issuer, owner, version string
	current                func() bool
}

// NotifyCodex is wired only to the personal-session expiry callback.
func (s *Service) NotifyCodex(owner, title, body, purpose string, data map[string]any) error {
	if owner == "" || owner == "." || owner == ".." || strings.ContainsAny(owner, "/\\") || purpose != "error" || data["error_code"] != "codex_auth_required" || getSessionIDFromData(data) == "" {
		return ErrStale
	}
	return s.deliver(deliveryGrant{ctx: context.Background(), issuer: "system:codex", owner: owner}, title, body, purpose, data)
}

var (
	ErrDelivery     = errors.New("notification delivery failed")
	ErrHistoryWrite = errors.New("notification history write failed")
)

func (s *Service) deliver(g deliveryGrant, title, body, notificationType string, data map[string]any) error {
	if g.issuer == "" || g.owner == "" || g.ctx == nil || g.ctx.Err() != nil {
		return ErrStale
	}
	rows, version, err := s.store.Subscriptions(g.ctx, g.owner, nil)
	if err != nil {
		return err
	}
	g.version = version
	if s.preferences != nil {
		g.preferences, err = s.preferences(g.ctx, g.owner)
		if err != nil {
			return err
		}
	}
	var subscriptions []Subscription
	for _, sub := range rows {
		if sub.UserID != g.owner {
			return ErrStale
		}
		if sub.Active && g.preferences.allows(sub) && s.isSubscribedToSession(sub, getSessionIDFromData(data)) && s.shouldSendNotification(sub, notificationType, data) {
			subscriptions = append(subscriptions, sub)
		}
	}
	errs := make([]error, len(subscriptions))
	sem := make(chan struct{}, 8)
	var group sync.WaitGroup
	for i, sub := range subscriptions {
		group.Add(1)
		go func() {
			defer group.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			errs[i] = s.attempt(g, sub, func() error { return s.sendToSubscription(sub, title, body, data) })
		}()
	}
	group.Wait()
	var lastError error
	successCount := 0
	for i, sub := range subscriptions {
		sendErr := errs[i]
		userID := g.owner
		if errors.Is(sendErr, ErrStale) {
			if lastError == nil {
				lastError = sendErr
			}
			continue
		}
		history := NotificationHistory{ID: uuid.NewString(), Issuer: g.issuer, DestinationHash: digest(sub.Endpoint), ConfigVersion: digest([]string{g.version, g.preferences.Revision}),
			UserID: userID, SubscriptionID: sub.ID, Title: title, Body: body,
			Type: notificationType, SessionID: getSessionIDFromData(data), Data: data,
			SentAt: time.Now(), Delivered: sendErr == nil,
		}
		if sendErr != nil {
			errMsg := "delivery failed"
			history.ErrorMessage = &errMsg
			lastError = fmt.Errorf("%w: %w", ErrDelivery, sendErr)
		} else {
			successCount++
		}
		_, histErr := s.store.History(g.ctx, userID, func(rows []NotificationHistory) ([]NotificationHistory, error) {
			rows = append(rows, history)
			if len(rows) > 100 {
				rows = rows[len(rows)-100:]
			}
			return rows, nil
		})
		if histErr != nil {
			return fmt.Errorf("%w: %w", ErrHistoryWrite, histErr)
		}
	}
	if successCount == 0 && lastError != nil {
		return fmt.Errorf("failed to send any notifications: %w", lastError)
	}
	return nil
}

var errTransient = errors.New("temporary push rejection")

// Only retry explicit temporary provider rejections. Never resolve a new
// destination on retry, even if the same endpoint has been re-registered.
func (s *Service) attempt(g deliveryGrant, sub Subscription, send func() error) error {
	fingerprint := digest(sub)
	for attempt := 0; ; attempt++ {
		rows, v, err := s.store.Subscriptions(g.ctx, g.owner, nil)
		if err != nil || v == "" || v != g.version || g.ctx.Err() != nil || g.current != nil && !g.current() {
			return ErrStale
		}
		if s.preferences != nil {
			now, err := s.preferences(g.ctx, g.owner)
			if err != nil || now.Revision != g.preferences.Revision || !now.allows(sub) {
				return ErrStale
			}
		}
		found := false
		for _, row := range rows {
			if row.UserID == g.owner && row.Active && fingerprint != "" && digest(row) == fingerprint {
				found = true
				break
			}
		}
		if !found {
			return ErrStale
		}
		err = send()
		if attempt != 0 || !errors.Is(err, errTransient) {
			return err
		}
	}
}
func (s *Service) sendToSubscription(sub Subscription, title, body string, data map[string]interface{}) error {
	var sendErr error
	subType := sub.Type
	if subType == "" {
		subType = SubscriptionTypeWebPush // backward compat
	}

	switch subType {
	case SubscriptionTypeWebPush:
		if s.webpush == nil {
			sendErr = fmt.Errorf("web push service not configured")
		} else {
			sendErr = s.webpush.SendNotification(sub, title, body, data)
		}
	case SubscriptionTypeSlack:
		if s.slack == nil {
			sendErr = fmt.Errorf("slack service not configured")
		} else {
			url := ""
			if u, ok := data["url"].(string); ok {
				url = u
			}
			initialMessage := ""
			if im, ok := data["initial_message"].(string); ok {
				initialMessage = im
			}
			sendErr = s.slack.SendDM(sub.Endpoint, title, body, url, initialMessage)
		}
	default:
		sendErr = fmt.Errorf("unsupported subscription type: %s", subType)
	}
	return sendErr
}

// ProcessWebhook handles incoming webhooks from agentapi
func (s *Service) ProcessWebhook(ctx context.Context, g auth.NotificationGrant[auth.NotificationWebhook], webhook WebhookRequest, current func() bool) error {
	if current == nil || webhook.SessionID == "" || !g.Matches(ctx, webhook.UserID, webhook.SessionID) {
		return ErrStale
	}
	// Map event types to notification parameters
	var title, body, notificationType string
	data := webhook.Data
	if data == nil {
		data = make(map[string]interface{})
	}
	// Set URL only if not already provided (e.g., enriched by the webhook handler)
	if _, exists := data["url"]; !exists {
		baseURL := ""
		if s.baseURLResolver != nil {
			baseURL = s.baseURLResolver()
		}
		if baseURL == "" {
			baseURL = os.Getenv("NOTIFICATION_BASE_URL")
		}
		if baseURL != "" {
			data["url"] = baseURL + "/sessions/" + webhook.SessionID
		} else {
			data["url"] = fmt.Sprintf("/sessions/%s", webhook.SessionID)
		}
	}

	switch webhook.EventType {
	case "message_received":
		title = "新しいメッセージ"
		body = "Claude からの返答が到着しました"
		notificationType = "message"
	case "status_change":
		status, _ := data["status"].(string)
		if status == "running" {
			title = "ステータス変更"
			body = "エージェントが応答中です"
		} else {
			title = "ステータス変更"
			body = "エージェントの応答が完了しました"
		}
		notificationType = "status_change"
	case "session_update":
		title = "セッション更新"
		body = "セッションが更新されました"
		notificationType = "session_update"
	case "error":
		title = "エラー発生"
		body = "セッションでエラーが発生しました"
		notificationType = "error"
	default:
		// Unknown event type, skip
		return nil
	}

	return s.deliver(deliveryGrant{ctx: ctx, issuer: g.Issuer(), owner: webhook.UserID, current: current}, title, body, notificationType, data)
}

// shouldSendNotification checks if a notification should be sent to a subscription
func (s *Service) shouldSendNotification(sub Subscription, notificationType string, data map[string]interface{}) bool {
	// "manual" notifications (explicitly triggered via API/CLI) are always delivered
	// regardless of the subscription's notification type filter.
	if notificationType == "manual" {
		return true
	}

	// Check if subscription wants this notification type
	if len(sub.NotificationTypes) > 0 {
		found := false
		for _, nt := range sub.NotificationTypes {
			if nt == notificationType {
				found = true
				break
			}
		}
		if !found {
			return false
		}
	}

	return true
}

// isSubscribedToSession checks if a subscription is for a specific session
func (s *Service) isSubscribedToSession(sub Subscription, sessionID string) bool {
	// Empty session_ids means subscribed to all sessions
	if len(sub.SessionIDs) == 0 {
		return true
	}

	// Check if the session is in the subscription's session list
	for _, sid := range sub.SessionIDs {
		if sid == sessionID {
			return true
		}
	}

	return false
}

// getSessionIDFromData extracts session ID from notification data
func getSessionIDFromData(data map[string]interface{}) string {
	if data == nil {
		return ""
	}

	if sessionID, ok := data["session_id"].(string); ok {
		return sessionID
	}

	return ""
}

// SendNotification sends a notification based on a SendNotificationRequest.
func (s *Service) SendNotification(ctx context.Context, g auth.NotificationGrant[auth.NotificationSend], req SendNotificationRequest, current func() bool) (*SendNotificationResponse, error) {
	if !g.Matches(ctx, req.UserID, req.SessionID) || req.SessionID != "" && current == nil {
		return nil, ErrStale
	}
	if req.Title == "" {
		return nil, fmt.Errorf("title is required")
	}
	if req.Body == "" {
		return nil, fmt.Errorf("body is required")
	}
	if req.SessionID == "" && req.UserID == "" {
		return nil, fmt.Errorf("either session_id or user_id is required")
	}

	data := make(map[string]interface{})
	if req.URL != "" {
		data["url"] = req.URL
	}
	if req.Icon != "" {
		data["icon"] = req.Icon
	}
	if req.InitialMessage != "" {
		data["initial_message"] = req.InitialMessage
	}

	if req.SessionID != "" {
		data["session_id"] = req.SessionID
	}
	err := s.deliver(deliveryGrant{ctx: ctx, issuer: g.Issuer(), owner: req.UserID, current: current}, req.Title, req.Body, "manual", data)
	if err != nil {
		return &SendNotificationResponse{Success: false, Message: err.Error()}, err
	}

	return &SendNotificationResponse{Success: true}, nil
}

// GetBaseDir returns the base directory for user data
func GetBaseDir() string {
	homeDir := os.Getenv("HOME")
	if homeDir == "" {
		homeDir = "/home/agentapi"
	}
	return filepath.Join(homeDir, ".agentapi-proxy")
}
