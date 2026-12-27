package controllers

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/labstack/echo/v4"
	runnercore "github.com/takutakahashi/agentapi-proxy/internal/core/sessionrunner"
	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
	"github.com/takutakahashi/agentapi-proxy/internal/settingsaccess"
	"github.com/takutakahashi/agentapi-proxy/internal/usecases/ports/repositories"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	typedcorev1 "k8s.io/client-go/kubernetes/typed/core/v1"
)

type slackPostingGrant struct {
	SettingsOwner string
	BotOwner      string
	BotScope      entities.ResourceScope
	BotTeam       string
	ProfileID     string
	ProfileOwner  string
	ProfileScope  entities.ResourceScope
	ProfileTeam   string
	Principal     string
	Scope         entities.ResourceScope
	Team          string
	Policy        *entities.SlackPostingPolicy
}

type slackPostingDelivery struct {
	ID          string    `json:"id"`
	SessionID   string    `json:"session_id"`
	SlackBotID  string    `json:"slackbot_id,omitempty"`
	SecretID    string    `json:"secret_id,omitempty"`
	Channel     string    `json:"channel"`
	Status      string    `json:"status"`
	DryRun      bool      `json:"dry_run"`
	CreatedAt   time.Time `json:"created_at"`
	SlackStatus int       `json:"slack_status,omitempty"`
}

type SlackPostingController struct {
	runners      runnercore.Store
	settings     repositories.SettingsRepository
	records      typedcorev1.ConfigMapInterface
	profiles     repositories.SessionProfileRepository
	bots         repositories.SlackBotRepository
	routes       repositories.SessionRouteRepository
	sessions     repositories.SessionManager
	resolveToken func(context.Context, *entities.SlackBot) (string, error)
	teamMember   func(context.Context, string, string) bool
}

func NewSlackPostingController(records typedcorev1.ConfigMapInterface, profiles repositories.SessionProfileRepository,
	bots repositories.SlackBotRepository, routes repositories.SessionRouteRepository, sessions repositories.SessionManager,
	resolveToken func(context.Context, *entities.SlackBot) (string, error), teamMember func(context.Context, string, string) bool, settings repositories.SettingsRepository) *SlackPostingController {
	return &SlackPostingController{records: records, profiles: profiles, bots: bots, routes: routes, sessions: sessions, resolveToken: resolveToken, teamMember: teamMember, settings: settings}
}

func (s *SlackPostingController) createRecord(ctx context.Context, kind, id string, value any) (*corev1.ConfigMap, error) {
	body, err := json.Marshal(value)
	if err != nil {
		return nil, err
	}
	return s.records.Create(ctx, &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{Name: "slack-posting-" + kind + "-" + id, Labels: map[string]string{"agentapi.proxy/slack-posting-" + kind: "true"}},
		Data:       map[string]string{"record.json": string(body)},
	}, metav1.CreateOptions{})
}

func (s *SlackPostingController) bind(ctx context.Context, id, principal string, req entities.StartRequest, profile *entities.SessionProfile) error {
	if profile == nil || profile.Config().SlackPosting() == nil {
		return nil
	}
	policy := profile.Config().SlackPosting()
	grant := slackPostingGrant{ProfileID: profile.ID(), ProfileOwner: profile.UserID(), ProfileScope: profile.Scope(),
		ProfileTeam: profile.TeamID(), Principal: principal, Scope: req.Scope, Team: req.TeamID, Policy: policy}
	if policy.SecretID != "" {
		grant.SettingsOwner = entities.SlackPostingSettingsOwner(profile, profile.Config())
	}
	if policy.SecretID != "" || policy.SlackBotID == entities.DefaultSlackPostingBotID {
		if _, err := s.profileToken(ctx, grant, profile); err != nil {
			return err
		}
	} else {
		bot, err := s.authorizedBot(ctx, grant)
		if err != nil {
			return err
		}
		grant.BotOwner, grant.BotScope, grant.BotTeam = bot.UserID(), bot.Scope(), bot.TeamID()
	}
	if _, err := s.createRecord(ctx, "grant", id, grant); err != nil {
		return echo.ErrServiceUnavailable.WithInternal(err)
	}
	return nil
}

func (s *SlackPostingController) authorizedBot(ctx context.Context, grant slackPostingGrant) (*entities.SlackBot, error) {
	bot, err := s.bots.Get(ctx, grant.Policy.SlackBotID)
	if err != nil || !bot.ValidOwner() || bot.ID() != grant.Policy.SlackBotID || bot.Status() != entities.SlackBotStatusActive {
		return nil, echo.ErrForbidden
	}
	if bot.Scope() == entities.ScopeTeam {
		if (grant.Scope == entities.ScopeTeam && grant.Team != bot.TeamID()) ||
			(grant.ProfileScope == entities.ScopeTeam && grant.ProfileTeam != bot.TeamID()) ||
			s.teamMember == nil || !s.teamMember(ctx, grant.Principal, bot.TeamID()) {
			return nil, echo.ErrForbidden
		}
	} else if grant.Scope == entities.ScopeTeam || grant.ProfileScope == entities.ScopeTeam || bot.UserID() != grant.Principal {
		return nil, echo.ErrForbidden
	}
	return bot, nil
}

func (s *SlackPostingController) profileToken(ctx context.Context, grant slackPostingGrant, profile *entities.SessionProfile) (string, error) {
	if grant.Policy.SecretID == "" {
		token, err := s.resolveToken(ctx, nil)
		if err != nil || !entities.ValidSlackBotToken(token) {
			return "", echo.NewHTTPError(http.StatusForbidden, "server default Slackbot is unavailable for profile posting")
		}
		return token, nil
	}

	cfg := profile.Config()
	owner := entities.SlackPostingSettingsOwner(profile, cfg)
	team := cfg.SettingsTeamID()
	if team == "" && profile.Scope() == entities.ScopeTeam {
		team = profile.TeamID()
	}
	if owner == "" || owner != grant.SettingsOwner || s.settings == nil {
		return "", echo.ErrForbidden
	}
	if team != "" {
		if (grant.Scope == entities.ScopeTeam && grant.Team != team) ||
			s.teamMember == nil || !s.teamMember(ctx, grant.Principal, team) {
			return "", echo.ErrForbidden
		}
	} else if grant.Scope == entities.ScopeTeam || owner != grant.Principal {
		return "", echo.ErrForbidden
	}
	settings, err := s.settings.FindByName(settingsaccess.Slack(ctx, owner), owner)
	if err != nil || settings == nil {
		return "", echo.ErrForbidden
	}
	token, err := settings.SlackPostingToken(grant.Policy.SecretID)
	if err != nil {
		return "", echo.ErrForbidden
	}
	return token, nil
}

func (s *SlackPostingController) authenticate(c echo.Context) error {
	id := c.Param("sessionId")
	if c.QueryParam("generation") != "" {
		route, status := AuthorizeAssignedRuntime(c, s.routes, s.runners)
		if status != http.StatusOK {
			return echo.NewHTTPError(status)
		}
		if route.DeletionRequestID != "" || !slackPostingSessionActive(route.Status) {
			return echo.ErrForbidden
		}
		return nil
	}
	validator, ok := s.sessions.(interface{ ValidateSessionControlToken(string, string) bool })
	token, bearer := strings.CutPrefix(c.Request().Header.Get("Authorization"), "Bearer ")
	if !ok || !bearer || !validator.ValidateSessionControlToken(id, token) {
		return echo.ErrUnauthorized
	}
	session := s.sessions.GetSession(id)
	if session == nil || !slackPostingSessionActive(session.Status()) {
		return echo.ErrForbidden
	}
	return nil
}

func slackPostingSessionActive(status string) bool {
	normalized, _ := entities.NormalizeSessionStatus(status)
	return normalized == entities.SessionStatusActive || normalized == entities.SessionStatusRunning
}

var slackWebAPIMethod = regexp.MustCompile(`^[a-zA-Z][a-zA-Z0-9]*(\.[a-zA-Z][a-zA-Z0-9]*)+$`)

func (s *SlackPostingController) Proxy(c echo.Context) error {
	method := c.Param("method")
	if !slackWebAPIMethod.MatchString(method) {
		return echo.ErrNotFound
	}
	return s.handleAPI(c, method)
}

func (s *SlackPostingController) Post(c echo.Context) error {
	return s.handleAPI(c, "chat.postMessage")
}

func (s *SlackPostingController) handleAPI(c echo.Context, method string) error {
	if err := s.authenticate(c); err != nil {
		return err
	}
	ctx := c.Request().Context()
	query, err := url.ParseQuery(c.Request().URL.RawQuery)
	if err != nil {
		return echo.ErrBadRequest
	}
	id := c.Param("sessionId")
	record, err := s.records.Get(ctx, "slack-posting-grant-"+id, metav1.GetOptions{})
	if err != nil {
		return echo.ErrForbidden
	}
	var grant slackPostingGrant
	if json.Unmarshal([]byte(record.Data["record.json"]), &grant) != nil || grant.Policy == nil {
		return echo.ErrForbidden
	}
	current, err := s.profiles.Get(ctx, grant.ProfileID)
	if err != nil || current == nil || current.UserID() != grant.ProfileOwner ||
		current.Scope() != grant.ProfileScope || current.TeamID() != grant.ProfileTeam {
		return echo.ErrForbidden
	}
	policy := current.Config().SlackPosting()
	if policy == nil || policy.SlackBotID != grant.Policy.SlackBotID || policy.SecretID != grant.Policy.SecretID {
		return echo.ErrForbidden
	}
	if grant.Policy.AllowWebAPI && policy.AllowWebAPI && policy.SecretID != "" {
		if method == "chat.postMessage" && query.Has("dry_run") {
			return echo.NewHTTPError(http.StatusBadRequest, "dry_run is only supported for channel-scoped Slack posting")
		}
		token, err := s.profileToken(ctx, grant, current)
		if err != nil {
			return err
		}
		return forwardSlackWebAPI(c, method, query, token)
	}
	if method != "chat.postMessage" || c.Request().Method != http.MethodPost {
		return echo.ErrForbidden
	}
	dryRuns := query["dry_run"]
	if len(dryRuns) > 1 || len(dryRuns) == 1 && dryRuns[0] != "true" && dryRuns[0] != "false" {
		return echo.NewHTTPError(http.StatusBadRequest, "dry_run must be true or false")
	}
	payload, channel, err := readSlackPostingPayload(c)
	if err != nil {
		return err
	}
	if !grant.Policy.Allows(channel) || !policy.Allows(channel) {
		return echo.ErrForbidden
	}
	var token string
	var bot *entities.SlackBot
	if policy.SecretID != "" || policy.SlackBotID == entities.DefaultSlackPostingBotID {
		token, err = s.profileToken(ctx, grant, current)
		if err != nil {
			return err
		}
	} else {
		bot, err = s.authorizedBot(ctx, grant)
		if err != nil {
			return err
		}
		if bot.UserID() != grant.BotOwner || bot.Scope() != grant.BotScope || bot.TeamID() != grant.BotTeam {
			return echo.ErrForbidden
		}
	}
	delivery := slackPostingDelivery{ID: uuid.NewString(), SessionID: id, SlackBotID: policy.SlackBotID, SecretID: policy.SecretID, Channel: channel,
		CreatedAt: time.Now().UTC(), Status: "pending", DryRun: len(dryRuns) == 1 && dryRuns[0] == "true"}
	if delivery.DryRun {
		delivery.Status = "dry_run"
	}
	row, err := s.createRecord(ctx, "delivery", delivery.ID, delivery)
	if err != nil {
		return echo.ErrServiceUnavailable.WithInternal(err)
	}
	c.Response().Header().Set("X-CCPlant-Slack-Delivery-ID", delivery.ID)
	if delivery.DryRun {
		return c.JSON(http.StatusOK, map[string]any{"ok": true, "dry_run": true, "delivery_id": delivery.ID})
	}

	if bot != nil {
		token, err = s.resolveToken(ctx, bot)
		if err != nil {
			token = ""
		}
	}
	status, retryAfter, response, outcome := s.send(ctx, token, payload)
	delivery.SlackStatus, delivery.Status = status, outcome
	encoded, err := json.Marshal(delivery)
	if err != nil {
		return echo.ErrInternalServerError.WithInternal(err)
	}
	row.Data["record.json"] = string(encoded)
	recordCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if _, err := s.records.Update(recordCtx, row, metav1.UpdateOptions{}); err != nil {
		return echo.ErrServiceUnavailable.WithInternal(err)
	}
	if retryAfter != "" {
		c.Response().Header().Set("Retry-After", retryAfter)
	}
	if response == nil {
		if status == http.StatusTooManyRequests {
			return c.JSON(status, map[string]any{"ok": false, "error": "ratelimited"})
		}
		return echo.ErrBadGateway
	}
	return c.JSONBlob(status, response)
}

func (s *SlackPostingController) Get(c echo.Context) error {
	if err := s.authenticate(c); err != nil {
		return err
	}
	id := c.Param("deliveryId")
	if _, err := uuid.Parse(id); err != nil {
		return echo.ErrNotFound
	}
	row, err := s.records.Get(c.Request().Context(), "slack-posting-delivery-"+id, metav1.GetOptions{})
	if err != nil {
		return echo.ErrNotFound
	}
	var delivery slackPostingDelivery
	if json.Unmarshal([]byte(row.Data["record.json"]), &delivery) != nil || delivery.SessionID != c.Param("sessionId") {
		return echo.ErrNotFound
	}
	return c.JSON(http.StatusOK, delivery)
}

func readSlackPostingPayload(c echo.Context) ([]byte, string, error) {
	req := c.Request()
	data, err := io.ReadAll(http.MaxBytesReader(c.Response(), req.Body, 1<<20))
	if err != nil {
		var limit *http.MaxBytesError
		if errors.As(err, &limit) {
			return nil, "", echo.NewHTTPError(http.StatusRequestEntityTooLarge)
		}
		return nil, "", echo.ErrBadRequest
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	first, err := decoder.Token()
	if err != nil || first != json.Delim('{') {
		return nil, "", echo.ErrBadRequest
	}
	fields := make(map[string]json.RawMessage)
	for decoder.More() {
		key, err := decoder.Token()
		if err != nil {
			return nil, "", echo.ErrBadRequest
		}
		name := key.(string)
		if _, duplicate := fields[name]; duplicate {
			return nil, "", echo.ErrBadRequest
		}
		switch strings.ToLower(name) {
		case "token", "as_user", "username", "icon_url", "icon_emoji":
			return nil, "", echo.ErrBadRequest
		}
		var value json.RawMessage
		if err := decoder.Decode(&value); err != nil {
			return nil, "", echo.ErrBadRequest
		}
		fields[name] = value
	}
	if _, err := decoder.Token(); err != nil || decoder.Decode(new(any)) != io.EOF {
		return nil, "", echo.ErrBadRequest
	}
	var channel string
	if json.Unmarshal(fields["channel"], &channel) != nil || channel == "" {
		return nil, "", echo.ErrBadRequest
	}
	for key := range fields {
		if strings.EqualFold(key, "channel") && key != "channel" {
			return nil, "", echo.ErrBadRequest
		}
	}
	return data, channel, nil
}

var slackPostingHTTPClient = &http.Client{
	Timeout:       20 * time.Second,
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

func (s *SlackPostingController) send(ctx context.Context, token string, data []byte) (int, string, []byte, string) {
	if !entities.ValidSlackBotToken(token) {
		return 0, "", nil, "failed"
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://slack.com/api/chat.postMessage", bytes.NewReader(data))
	if err != nil {
		return 0, "", nil, "failed"
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	resp, err := slackPostingHTTPClient.Do(req)
	if err != nil {
		return 0, "", nil, "unknown"
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, (2<<20)+1))
	if err != nil || len(raw) > 2<<20 || !json.Valid(raw) || bytes.Contains(raw, []byte(token)) {
		return resp.StatusCode, resp.Header.Get("Retry-After"), nil, "unknown"
	}
	var result struct {
		OK bool `json:"ok"`
	}
	outcome := "failed"
	if resp.StatusCode >= 200 && resp.StatusCode < 300 && json.Unmarshal(raw, &result) == nil && result.OK {
		outcome = "delivered"
	} else if resp.StatusCode >= 500 {
		outcome = "unknown"
	}
	return resp.StatusCode, resp.Header.Get("Retry-After"), raw, outcome
}

func (s *SlackPostingController) deleteGrant(ctx context.Context, id string) {
	cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if err := s.records.Delete(cleanupCtx, "slack-posting-grant-"+id, metav1.DeleteOptions{}); err != nil && !apierrors.IsNotFound(err) {
		log.Printf("Slack posting grant cleanup failed for session %s: %v", id, err)
	}
}

func (s *SlackPostingController) WithRunnerStore(store runnercore.Store) *SlackPostingController {
	s.runners = store
	return s
}
