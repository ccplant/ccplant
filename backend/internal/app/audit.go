package app

import (
	"log/slog"
	"net"
	"os"
	"strings"

	"github.com/labstack/echo/v4"
	"github.com/takutakahashi/agentapi-proxy/internal/modules/auditlog"
)

func auditIPExtractor(trustedCIDRs string) echo.IPExtractor {
	options := []echo.TrustOption{
		echo.TrustLoopback(false),
		echo.TrustLinkLocal(false),
		echo.TrustPrivateNet(false),
	}
	for _, raw := range strings.Split(trustedCIDRs, ",") {
		if strings.TrimSpace(raw) == "" {
			continue
		}
		_, network, err := net.ParseCIDR(strings.TrimSpace(raw))
		if err != nil {
			slog.Error("invalid AGENTAPI_AUDIT_TRUSTED_PROXY_CIDRS, using direct peer addresses")
			return echo.ExtractIPDirect()
		}
		options = append(options, echo.TrustIPRange(network))
	}
	return echo.ExtractIPFromXFFHeader(options...)
}

func (s *Server) setupAudit() {
	if s.kvStore == nil && s.persistenceClient == nil {
		return
	}
	store := auditlog.NewStore(s.GetApplicationKVStore(), s.namespace)
	if apiRequestAuditEnabled() {
		s.echo.Pre(store.APIRequests(auditIPExtractor(os.Getenv("AGENTAPI_AUDIT_TRUSTED_PROXY_CIDRS"))))
	}
	store.Register(s.echo, s.sessionRouteRepo, s.sessionManager, s.sessionRunnerStore)
	s.auditCancel = store.StartRetention()
}

func apiRequestAuditEnabled() bool {
	return os.Getenv("AGENTAPI_API_AUDIT_DISABLED") != "1"
}
