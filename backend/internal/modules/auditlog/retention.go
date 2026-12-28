package auditlog

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/takutakahashi/agentapi-proxy/pkg/authzscope"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"time"

	"github.com/labstack/echo/v4"
	"github.com/takutakahashi/agentapi-proxy/internal/infrastructure/kvstore"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

const retentionKey = "ccplant-retention-audit-system"

type Retention struct {
	Days    int    `json:"days"`
	Version string `json:"version"`
}

func (s *Store) loadPolicy(ctx context.Context) (Retention, error) {
	r, err := s.kv.Get(ctx, kvstore.KindConfigMap, s.namespace, retentionKey)
	if errors.Is(err, kvstore.ErrNotFound) {
		return Retention{Version: "0"}, nil
	}
	if err != nil {
		return Retention{}, err
	}
	var doc corev1.ConfigMap
	if json.Unmarshal(r.Value, &doc) != nil || r.Kind != kvstore.KindConfigMap || r.Namespace != s.namespace || doc.Namespace != s.namespace || r.Key != retentionKey || doc.Name != retentionKey || doc.Data["scope"] != authzscope.ScopeSystem || !authzscope.Allows(authzscope.ResourceScope(doc.Data["scope"], doc.Data["user_id"], doc.Data["team_id"]), authzscope.SystemScope()) || r.Version <= 0 {
		return Retention{}, kvstore.ErrAccessDenied
	}
	days, err := strconv.Atoi(doc.Data["days"])
	if err != nil || days < 0 || days > 3650 {
		return Retention{}, kvstore.ErrAccessDenied
	}
	return Retention{days, strconv.FormatInt(r.Version, 10)}, nil
}
func (s *Store) getRetention(c echo.Context) error {
	ctx := c.Request().Context()
	g, err := authorize(ctx, s, retentionRead{})
	if err != nil {
		return err
	}
	policy, err := s.readPolicy(ctx, g)
	if err != nil {
		return echo.ErrServiceUnavailable
	}
	c.Response().Header().Set("Cache-Control", "no-store")
	return c.JSON(200, policy)
}
func (s *Store) readPolicy(ctx context.Context, g grant[retentionRead]) (Retention, error) {
	if !g.valid(ctx, s) {
		return Retention{}, kvstore.ErrAccessDenied
	}
	return s.loadPolicy(ctx)
}
func (s *Store) setRetention(c echo.Context) error {
	ctx := c.Request().Context()
	if _, err := authorize(ctx, s, retentionUpdate{}); err != nil {
		return err
	}
	var in struct {
		Days    *int   `json:"days"`
		Version string `json:"version"`
	}
	d := json.NewDecoder(http.MaxBytesReader(c.Response(), c.Request().Body, 1024))
	d.DisallowUnknownFields()
	if d.Decode(&in) != nil || d.Decode(new(any)) != io.EOF || in.Days == nil || *in.Days < 0 || *in.Days > 3650 || in.Version == "" {
		return echo.ErrBadRequest
	}
	g, err := authorize(ctx, s, retentionUpdate{Retention{*in.Days, in.Version}})
	if err != nil {
		return err
	}
	result, err := s.savePolicy(ctx, g)
	if errors.Is(err, kvstore.ErrConflict) {
		return echo.ErrConflict
	}
	if err != nil {
		return echo.ErrServiceUnavailable
	}
	c.Response().Header().Set("Cache-Control", "no-store")
	return c.JSON(200, result)
}
func (s *Store) savePolicy(ctx context.Context, g grant[retentionUpdate]) (Retention, error) {
	if !g.valid(ctx, s) || g.target.Days < 0 || g.target.Days > 3650 {
		return Retention{}, kvstore.ErrAccessDenied
	}
	var result Retention
	err := s.withPolicyLock(ctx, func(ctx context.Context) error {
		var err error
		result, err = s.writePolicy(ctx, g)
		return err
	})
	return result, err
}
func (s *Store) writePolicy(ctx context.Context, g grant[retentionUpdate]) (Retention, error) {
	if !g.valid(ctx, s) {
		return Retention{}, kvstore.ErrAccessDenied
	}
	current, err := s.loadPolicy(ctx)
	if err != nil {
		return Retention{}, err
	}
	if current.Version != g.target.Version {
		return Retention{}, kvstore.ErrConflict
	}
	doc := corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: retentionKey, Namespace: s.namespace}, Data: map[string]string{"scope": authzscope.ScopeSystem, "days": strconv.Itoa(g.target.Days)}}
	value, err := json.Marshal(doc)
	if err != nil {
		return Retention{}, err
	}
	version, err := strconv.ParseInt(current.Version, 10, 64)
	if err != nil {
		return Retention{}, err
	}
	r := kvstore.Record{Kind: kvstore.KindConfigMap, Namespace: s.namespace, Key: retentionKey, Value: value, Version: version}
	if version == 0 {
		r, err = s.kv.Create(ctx, r)
	} else {
		r, err = s.kv.Update(ctx, r)
	}
	if err != nil {
		return Retention{}, err
	}
	return Retention{g.target.Days, strconv.FormatInt(r.Version, 10)}, nil
}

// StartRetention is an in-process service. Only persisted policy can enable
// deletion. Each sweep reloads authority, never a grant from the HTTP update.
func (s *Store) StartRetention() func() {
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		timer := time.NewTicker(time.Hour)
		defer timer.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case now := <-timer.C:
				if err := s.sweep(ctx, now); err != nil && ctx.Err() == nil {
					slog.Error("audit retention sweep failed")
				}
			}
		}
	}()
	return func() { cancel(); <-done }
}

type expiration struct {
	store   *Store
	policy  Retention
	key     string
	version int64
	cutoff  time.Time
}

func (s *Store) sweep(ctx context.Context, now time.Time) error {
	p, err := s.loadPolicy(ctx)
	if err != nil || p.Days == 0 {
		return err
	}
	pager, ok := s.kv.(kvstore.AuditPager)
	if !ok {
		return kvstore.ErrAccessDenied
	}
	cursor := ""
	for {
		records, next, err := pager.ListAuditPage(ctx, s.namespace, cursor, 50)
		if err != nil {
			return err
		}
		for _, r := range records {
			e, err := s.decode(r)
			cutoff := now.UTC().AddDate(0, 0, -p.Days)
			if err != nil || !e.RecordedAt.Before(cutoff) {
				continue
			}
			if err := s.expire(ctx, expiration{s, p, r.Key, r.Version, cutoff}); err != nil && !errors.Is(err, kvstore.ErrNotFound) {
				return err
			}
		}
		if next == "" {
			return nil
		}
		if next == cursor {
			return kvstore.ErrInvalidAuditCursor
		}
		cursor = next
	}
}
func (s *Store) expire(ctx context.Context, g expiration) error {
	if g.store != s || g.policy.Days <= 0 || g.version <= 0 {
		return kvstore.ErrAccessDenied
	}
	return s.withPolicyLock(ctx, func(ctx context.Context) error {
		r, err := s.kv.Get(ctx, kvstore.KindSecret, s.namespace, g.key)
		if err != nil {
			return err
		}
		e, err := s.decode(r)
		if err != nil || r.Version != g.version || !e.RecordedAt.Before(g.cutoff) {
			return kvstore.ErrConflict
		}
		policy, err := s.loadPolicy(ctx)
		if err != nil {
			return err
		}
		if policy != g.policy {
			return kvstore.ErrConflict
		}
		return s.kv.Delete(ctx, r.Kind, s.namespace, g.key, g.version)
	})
}

// Serialize expiration and policy changes across all replicas. Use a
// distinct lock identity so replication may still lock the actual records.
func (s *Store) withPolicyLock(ctx context.Context, fn func(context.Context) error) error {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	return kvstore.WithRecordLock(ctx, s.kv, kvstore.Record{Kind: kvstore.KindConfigMap, Namespace: s.namespace, Key: "audit-retention-guard"}, fn)
}
