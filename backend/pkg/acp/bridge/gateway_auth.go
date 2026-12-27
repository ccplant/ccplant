package bridge

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"io"
	"net/http"
	"time"

	"github.com/google/uuid"
	"github.com/labstack/echo/v4"
	"golang.org/x/crypto/nacl/box"

	"github.com/takutakahashi/agentapi-proxy/pkg/acp"
)

const gatewayChallengeTTL = 5 * time.Minute

type gatewayChallenge struct {
	ID        string                  `json:"challengeId"`
	ExpiresAt time.Time               `json:"expiresAt"`
	Status    string                  `json:"status"`
	Methods   []acp.GatewayAuthMethod `json:"methods"`
}

type gatewayAuthParams struct {
	SessionID   string                  `json:"sessionId"`
	ChallengeID string                  `json:"challengeId"`
	MethodID    string                  `json:"methodId"`
	Gateway     acp.GatewayAuthSettings `json:"gateway"`
}

func (s *Server) gatewayPublic() *[32]byte {
	s.gatewayKeyOnce.Do(func() {
		s.gatewayPublicKey, s.gatewayPrivateKey, _ = box.GenerateKey(rand.Reader)
	})
	return s.gatewayPublicKey
}

func (s *Server) handleGatewayAuthKey(c echo.Context) error {
	c.Response().Header().Set("Cache-Control", "no-store")
	key := s.gatewayPublic()
	if key == nil {
		return c.NoContent(http.StatusServiceUnavailable)
	}
	return c.JSON(http.StatusOK, key[:])
}

func (s *Server) handleGatewayAuth(c echo.Context) error {
	c.Response().Header().Set("Cache-Control", "no-store")
	c.Request().Body = http.MaxBytesReader(c.Response(), c.Request().Body, 68<<10)
	body, err := io.ReadAll(c.Request().Body)
	if err == nil && c.Request().Header.Get("Content-Type") == "application/octet-stream" {
		if publicKey := s.gatewayPublic(); publicKey != nil {
			body, _ = box.OpenAnonymous(nil, body, publicKey, s.gatewayPrivateKey)
		} else {
			body = nil
		}
	}
	var env rpcEnvelope
	if err != nil || json.Unmarshal(body, &env) != nil || env.JSONRPC != "2.0" {
		return c.JSON(http.StatusOK, rpcErrorResp(nil, -32600, "invalid gateway authentication request"))
	}
	var params gatewayAuthParams
	invalid := func(message string) error {
		return c.JSON(http.StatusOK, rpcErrorResp(env.ID, -32602, message))
	}
	b := s.bridge
	if env.ID == nil || len(env.Params) > 64<<10 || json.Unmarshal(env.Params, &params) != nil ||
		params.SessionID == "" || params.SessionID != b.sessionId {
		return invalid("gateway authentication requires the active session")
	}
	if b.acp == nil {
		return invalid("gateway authentication unavailable")
	}
	result, message := b.gatewayAuth(env.Method, params)
	if message != "" {
		return invalid(message)
	}
	return c.JSON(http.StatusOK, jsonRPCMsg{JSONRPC: "2.0", ID: env.ID, Result: result})
}

func (b *Bridge) gatewayAuth(method string, params gatewayAuthParams) (gatewayChallenge, string) {
	b.gatewayMu.Lock()
	defer b.gatewayMu.Unlock()
	challenge := &b.gateway
	if challenge.Status == "pending" && !time.Now().Before(challenge.ExpiresAt) {
		challenge.Status = "expired"
	}
	switch method {
	case "_ccplant/gateway_auth/start":
		methods := b.acp.GatewayAuthMethods()
		if len(methods) == 0 {
			return gatewayChallenge{}, "gateway authentication unavailable"
		}
		if challenge.Status != "pending" && challenge.Status != "submitting" {
			*challenge = gatewayChallenge{
				ID: uuid.NewString(), ExpiresAt: time.Now().Add(gatewayChallengeTTL),
				Status: "pending", Methods: methods,
			}
		}
	case "_ccplant/gateway_auth/status", "_ccplant/gateway_auth/cancel", "_ccplant/gateway_auth/complete":
		latest := method == "_ccplant/gateway_auth/status" && params.ChallengeID == ""
		if challenge.ID == "" || (!latest && params.ChallengeID != challenge.ID) {
			return gatewayChallenge{}, "unknown gateway authentication challenge"
		}
		switch method {
		case "_ccplant/gateway_auth/cancel":
			if challenge.Status != "pending" {
				return gatewayChallenge{}, "gateway authentication challenge is no longer pending"
			}
			challenge.Status = "cancelled"
		case "_ccplant/gateway_auth/complete":
			offered := false
			for _, candidate := range challenge.Methods {
				offered = offered || candidate.ID == params.MethodID
			}
			if challenge.Status != "pending" || !offered || !params.Gateway.Valid() || b.Status() == "running" {
				return gatewayChallenge{}, "invalid or inactive gateway authentication challenge"
			}
			challenge.Status = "submitting"
			go b.submitGatewayAuth(challenge.ExpiresAt, params.MethodID, params.Gateway)
		}
	default:
		return gatewayChallenge{}, "unknown gateway authentication method"
	}
	return *challenge, ""
}

func (b *Bridge) submitGatewayAuth(deadline time.Time, methodID string, settings acp.GatewayAuthSettings) {
	// Finish independently of the HTTP connection so a reconnect can read the outcome.
	ctx, cancel := context.WithDeadline(context.Background(), deadline)
	defer cancel()
	err := b.acp.AuthenticateGateway(ctx, methodID, settings)
	b.gatewayMu.Lock()
	defer b.gatewayMu.Unlock()
	b.gateway.Status = "completed"
	if err != nil {
		b.gateway.Status = "failed"
	}
}
