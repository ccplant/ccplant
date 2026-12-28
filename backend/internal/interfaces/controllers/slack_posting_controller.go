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
	"reflect"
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
	BotRevision                                             string
	SessionID, BindingID                                    string
	ProfileVersion                                          int
	ProfileCreated, BotCreated, BotVersion, SettingsVersion int64
	SettingsOwner                                           string
	BotOwner                                                string
	BotScope                                                entities.ResourceScope
	BotTeam                                                 string
	ProfileID                                               string
	ProfileOwner                                            string
	ProfileScope                                            entities.ResourceScope
	ProfileTeam                                             string
	Principal                                               string
	Scope                                                   entities.ResourceScope
	Team                                                    string
	Policy                                                  *entities.SlackPostingPolicy
}

type slackPostingDelivery struct {
	BindingID   string    `json:"binding_id,omitempty"`
	Generation  string    `json:"generation,omitempty"`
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

func (s *SlackPostingController) createBinding(ctx context.Context, g slackPostingGrant) (*corev1.ConfigMap, error) {
	if g.BindingID == "" || g.SessionID == "" || g.Policy == nil || g.Principal == "" || ctx.Err() != nil {
		return nil, echo.ErrForbidden
	}
	return s.records.Create(ctx, postingRecord("grant", g.SessionID, g), metav1.CreateOptions{})
}
func postingRecord(kind, id string, value any) *corev1.ConfigMap {
	body, _ := json.Marshal(value)
	return &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{Name: "slack-posting-" + kind + "-" + id, Labels: map[string]string{"agentapi.proxy/slack-posting-" + kind: "true"}},
		Data:       map[string]string{"record.json": string(body)},
	}
}

func (s *SlackPostingController) bind(ctx context.Context, id, principal string, req entities.StartRequest, profile *entities.SessionProfile) error {
	if profile == nil || profile.Config().SlackPosting() == nil {
		return nil
	}
	policy := profile.Config().SlackPosting()
	if req.Scope == "" {
		req.Scope = entities.ScopeUser
	}
	if principal == "" || id == "" || profile.UserID() == "" || profile.ID() == "" || !validPostingScope(req.Scope, req.TeamID) {
		return echo.ErrForbidden
	}
	grant := slackPostingGrant{SessionID: id, BindingID: uuid.NewString(), ProfileVersion: profile.Version(), ProfileCreated: profile.CreatedAt().UnixNano(), ProfileID: profile.ID(), ProfileOwner: profile.UserID(), ProfileScope: profile.Scope(),
		ProfileTeam: profile.TeamID(), Principal: principal, Scope: req.Scope, Team: req.TeamID, Policy: policy}
	if profile.Scope() == entities.ScopeTeam {
		if profile.TeamID() == "" || s.teamMember == nil || !s.teamMember(ctx, principal, profile.TeamID()) || req.Scope == entities.ScopeTeam && profile.TeamID() != req.TeamID {
			return echo.ErrForbidden
		}
	} else if profile.Scope() != entities.ScopeUser || profile.UserID() != principal || profile.TeamID() != "" {
		return echo.ErrForbidden
	}
	if policy.SecretID != "" {
		grant.SettingsOwner = entities.SlackPostingSettingsOwner(profile, profile.Config())
		if s.settings == nil || grant.SettingsOwner == "" {
			return echo.ErrForbidden
		}
		settings, err := s.settings.FindByName(settingsaccess.Slack(ctx, grant.SettingsOwner), grant.SettingsOwner)
		if err != nil || settings == nil {
			return echo.ErrForbidden
		}
		grant.SettingsVersion = settings.UpdatedAt().UnixNano()
	}
	if policy.SecretID != "" || policy.EffectiveBotID() == entities.DefaultSlackPostingBotID {
		if _, err := s.profileToken(ctx, grant, profile); err != nil {
			return err
		}
	} else {
		bot, err := s.authorizedBot(ctx, grant)
		if err != nil {
			return err
		}
		grant.BotRevision = bot.Revision()
		grant.BotVersion, grant.BotCreated = bot.UpdatedAt().UnixNano(), bot.CreatedAt().UnixNano()
		grant.BotOwner, grant.BotScope, grant.BotTeam = bot.UserID(), bot.Scope(), bot.TeamID()
	}
	if _, err := s.createBinding(ctx, grant); err != nil {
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
	if err != nil || settings == nil || grant.SettingsVersion != 0 && grant.SettingsVersion != settings.UpdatedAt().UnixNano() {
		return "", echo.ErrForbidden
	}
	token, err := settings.SlackPostingToken(grant.Policy.SecretID)
	if err != nil {
		return "", echo.ErrForbidden
	}
	return token, nil
}

func (s *SlackPostingController) authenticate(c echo.Context, g slackPostingGrant) error {
	q := c.QueryParams()
	if len(c.Request().Header.Values("Authorization")) != 1 || len(q["generation"]) > 1 || q.Has("generation") && q.Get("generation") == "" || c.Request().Context().Err() != nil {
		return echo.ErrUnauthorized
	}
	id := c.Param("sessionId")
	if c.QueryParam("generation") != "" {
		route, status := AuthorizeAssignedRuntime(c, s.routes, s.runners)
		if status != http.StatusOK {
			return echo.NewHTTPError(status)
		}
		if route.SessionID != id || route.UserID != g.Principal || route.Scope != string(g.Scope) || route.TeamID != g.Team || route.DeletionRequestID != "" || !slackPostingSessionActive(route.Status) {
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
	if session == nil || session.ID() != id || session.UserID() != g.Principal || session.Scope() != g.Scope || session.TeamID() != g.Team || !slackPostingSessionActive(session.Status()) {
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
	ctx := c.Request().Context()
	query, err := url.ParseQuery(c.Request().URL.RawQuery)
	if err != nil {
		return echo.ErrBadRequest
	}
	id := c.Param("sessionId")
	access, err := s.postingAccess(c, method)
	if err != nil {
		return err
	}
	grant, current := access.binding, access.profile
	policy := current.Config().SlackPosting()
	if grant.Policy.AllowWebAPI && policy.AllowWebAPI && policy.SecretID != "" {
		if method == "chat.postMessage" && query.Has("dry_run") {
			return echo.NewHTTPError(http.StatusBadRequest, "dry_run is only supported for channel-scoped Slack posting")
		}
		token, err := s.profileToken(ctx, grant, current)
		if err != nil {
			return err
		}
		if !access.matches(c, method) {
			return echo.ErrForbidden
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
	if len(query["channel"]) > 0 || query.Has("token") {
		return echo.ErrBadRequest
	}
	delivery := slackPostingDelivery{BindingID: grant.BindingID, Generation: c.QueryParam("generation"), ID: uuid.NewString(), SessionID: id, SlackBotID: policy.EffectiveBotID(), SecretID: policy.SecretID, Channel: channel,
		CreatedAt: time.Now().UTC(), Status: "pending", DryRun: len(dryRuns) == 1 && dryRuns[0] == "true"}
	if delivery.DryRun {
		delivery.Status = "dry_run"
	}
	access.deliveryID = delivery.ID
	access.channel = channel
	row, err := access.reserve(c, delivery)
	if errors.Is(err, echo.ErrForbidden) {
		return err
	}
	if err != nil {
		return echo.ErrServiceUnavailable.WithInternal(err)
	}
	c.Response().Header().Set("X-CCPlant-Slack-Delivery-ID", delivery.ID)
	if delivery.DryRun {
		return c.JSON(http.StatusOK, map[string]any{"ok": true, "dry_run": true, "delivery_id": delivery.ID})
	}

	var token string
	if policy.SecretID != "" || policy.EffectiveBotID() == entities.DefaultSlackPostingBotID {
		token, err = s.profileToken(ctx, grant, current)
	} else {
		var bot *entities.SlackBot
		bot, err = s.authorizedBot(ctx, grant)
		if err == nil && grant.BotRevision == bot.Revision() && grant.BotVersion == bot.UpdatedAt().UnixNano() && grant.BotCreated == bot.CreatedAt().UnixNano() {
			token, err = s.resolveToken(ctx, bot)
		}
	}
	if err != nil || token == "" {
		return echo.ErrForbidden
	}
	if !access.allowsDelivery(c, delivery) {
		return echo.ErrForbidden
	}
	status, retryAfter, response, outcome := s.send(ctx, token, payload)
	delivery.SlackStatus, delivery.Status = status, outcome
	encoded, err := json.Marshal(delivery)
	if err != nil {
		return echo.ErrInternalServerError.WithInternal(err)
	}
	if row.Name != "slack-posting-delivery-"+delivery.ID || !access.allowsDelivery(c, delivery) {
		return echo.ErrForbidden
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
	access, err := s.postingAccess(c, "history")
	if err != nil {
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
	if json.Unmarshal([]byte(row.Data["record.json"]), &delivery) != nil || delivery.ID != id || !access.allowsDelivery(c, delivery) {
		return echo.ErrNotFound
	}
	delivery.BindingID, delivery.Generation = "", ""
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
	row, err := s.records.Get(cleanupCtx, "slack-posting-grant-"+id, metav1.GetOptions{})
	if err != nil || id == "" {
		return
	}
	var binding slackPostingGrant
	if json.Unmarshal([]byte(row.Data["record.json"]), &binding) != nil || binding.SessionID != id {
		return
	}
	if err := s.records.Delete(cleanupCtx, row.Name, metav1.DeleteOptions{Preconditions: &metav1.Preconditions{ResourceVersion: &row.ResourceVersion, UID: &row.UID}}); err != nil && !apierrors.IsNotFound(err) {
		log.Printf("Slack posting grant cleanup failed for session %s: %v", id, err)
	}
}

func (s *SlackPostingController) WithRunnerStore(store runnercore.Store) *SlackPostingController {
	s.runners = store
	return s
}

// postingPermit is request-local. Only the binding is durable.
type postingPermit struct {
	channel                       string
	controller                    *SlackPostingController
	request                       *http.Request
	method, uri, verb, deliveryID string
	binding                       slackPostingGrant
	profile                       *entities.SessionProfile
}

func (s *SlackPostingController) postingAccess(c echo.Context, method string) (postingPermit, error) {
	var denied postingPermit
	ctx := c.Request().Context()
	id := c.Param("sessionId")
	if id == "" || method == "" {
		return denied, echo.ErrForbidden
	}
	record, err := s.records.Get(ctx, "slack-posting-grant-"+id, metav1.GetOptions{})
	var g slackPostingGrant
	if err != nil || json.Unmarshal([]byte(record.Data["record.json"]), &g) != nil || g.SessionID != id || g.BindingID == "" || g.Policy == nil || g.Principal == "" {
		return denied, echo.ErrForbidden
	}
	if err := s.authenticate(c, g); err != nil {
		return denied, err
	}
	profile, err := s.profiles.Get(ctx, g.ProfileID)
	if err != nil || profile == nil || profile.ID() != g.ProfileID || profile.UserID() != g.ProfileOwner || profile.Scope() != g.ProfileScope || profile.TeamID() != g.ProfileTeam || profile.Version() != g.ProfileVersion || profile.CreatedAt().UnixNano() != g.ProfileCreated || !reflect.DeepEqual(profile.Config().SlackPosting(), g.Policy) {
		return denied, echo.ErrForbidden
	}
	if g.ProfileScope == entities.ScopeTeam && (s.teamMember == nil || !s.teamMember(ctx, g.Principal, g.ProfileTeam)) {
		return denied, echo.ErrForbidden
	}
	if g.Policy.SecretID != "" || g.Policy.EffectiveBotID() == entities.DefaultSlackPostingBotID {
		if _, err := s.profileToken(ctx, g, profile); err != nil {
			return denied, err
		}
	} else {
		bot, err := s.authorizedBot(ctx, g)
		if err != nil || bot.ID() != g.Policy.SlackBotID || bot.UserID() != g.BotOwner || bot.Scope() != g.BotScope || bot.TeamID() != g.BotTeam || bot.CreatedAt().UnixNano() != g.BotCreated || bot.Revision() != g.BotRevision || bot.UpdatedAt().UnixNano() != g.BotVersion {
			return denied, echo.ErrForbidden
		}
	}
	r := c.Request()
	return postingPermit{controller: s, request: r, method: method, uri: r.URL.RequestURI(), verb: r.Method, deliveryID: c.Param("deliveryId"), binding: g, profile: profile}, nil
}

func (a postingPermit) matches(c echo.Context, method string) bool {
	if a.request != c.Request() || a.method != method || a.verb != c.Request().Method || a.uri != c.Request().URL.RequestURI() || method == "history" && a.deliveryID != c.Param("deliveryId") {
		return false
	}
	fresh, err := a.controller.postingAccess(c, method)
	return err == nil && reflect.DeepEqual(fresh.binding, a.binding)
}
func (a postingPermit) allowsDelivery(c echo.Context, d slackPostingDelivery) bool {
	g := a.binding
	if g.Policy == nil || g.Policy.AllowWebAPI || d.BindingID != g.BindingID || d.SessionID != g.SessionID || d.Generation != c.QueryParam("generation") || d.SlackBotID != g.Policy.EffectiveBotID() || d.SecretID != g.Policy.SecretID || !g.Policy.Allows(d.Channel) {
		return false
	}
	if a.method == "history" {
		return d.ID == a.deliveryID && a.matches(c, "history")
	}
	return d.Channel == a.channel && d.ID == a.deliveryID && d.DryRun == (c.QueryParam("dry_run") == "true") && a.matches(c, "chat.postMessage")
}

func (a postingPermit) reserve(c echo.Context, d slackPostingDelivery) (*corev1.ConfigMap, error) {
	if a.method != "chat.postMessage" || !a.allowsDelivery(c, d) {
		return nil, echo.ErrForbidden
	}
	return a.controller.records.Create(c.Request().Context(), postingRecord("delivery", d.ID, d), metav1.CreateOptions{})
}

func validPostingScope(scope entities.ResourceScope, team string) bool {
	return scope == entities.ScopeUser && team == "" || scope == entities.ScopeTeam && team != ""
}
