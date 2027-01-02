//go:build e2e

package provisioner

import (
	"context"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/takutakahashi/agentapi-proxy/pkg/sessionsettings"
)

func TestPreviewManifestRetry(t *testing.T) {
	endpoint := strings.TrimRight(os.Getenv("E2E_TARGET_API_URL"), "/")
	if endpoint == "" {
		t.Fatal("missing preview endpoint")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Second)
	defer cancel()
	var attempts []time.Time
	client := &http.Client{Timeout: 8 * time.Second, Transport: roundTripperFunc(func(r *http.Request) (*http.Response, error) {
		attempts = append(attempts, time.Now())
		resp, err := http.DefaultTransport.RoundTrip(r)
		if err != nil || resp.StatusCode != http.StatusUnauthorized {
			t.Errorf("expected HTTP 401 from preview, error=%v", err)
			cancel()
		}
		if len(attempts) == 2 {
			cancel()
		}
		return resp, err
	})}
	runOneStorageSync(ctx, client, endpoint, "invalid-"+uuid.NewString(), sessionsettings.StorageAttachment{StorageID: uuid.NewString(), MountPath: t.TempDir(), ReadOnly: true})
	if len(attempts) != 3 || attempts[1].Sub(attempts[0]) < 20*time.Second || attempts[2].Sub(attempts[1]) >= 10*time.Second {
		t.Fatalf("expected backed-off retry then shutdown flush, attempts=%v", attempts)
	}
}
