//go:build e2e

package api_test

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/ccplant/ccplant/e2e/pkg/apitest"
)

func TestS3ProjectedWebIdentity(t *testing.T) {
	namespace := os.Getenv("E2E_SESSION_MANAGER_NAMESPACE")
	role := os.Getenv("E2E_PARAM_S3_ROLE_ARN")
	if namespace == "" || role == "" {
		t.Fatal("E2E_SESSION_MANAGER_NAMESPACE and E2E_PARAM_S3_ROLE_ARN are required")
	}
	audience := os.Getenv("E2E_PARAM_TOKEN_AUDIENCE")
	if audience == "" {
		audience = "sts.amazonaws.com"
	}

	ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
	defer cancel()
	raw, err := apitest.KubectlCommand(ctx, namespace, "get", "pods",
		"-l", "app.kubernetes.io/component=session-manager", "--field-selector=status.phase=Running",
		"-o", "jsonpath={.items[0].metadata.name}{' '}{.items[0].spec.serviceAccountName}").Output()
	pod := strings.Fields(string(raw))
	if err != nil || len(pod) != 2 {
		t.Fatalf("find running Session Manager Pod and ServiceAccount: %v", err)
	}

	payload, err := apitest.KubectlCommand(ctx, namespace, "exec", pod[0], "-c", "session-manager", "--",
		"sh", "-ec", `
test "$AWS_ROLE_ARN" = "$1"
test -n "$AWS_WEB_IDENTITY_TOKEN_FILE"
cut -s -d . -f 2 "$AWS_WEB_IDENTITY_TOKEN_FILE"
`, "verify-projected-token", role).Output()
	if err != nil {
		t.Fatalf("read claims from projected token in Session Manager: %v", err)
	}
	decoded, err := base64.RawURLEncoding.DecodeString(strings.TrimSpace(string(payload)))
	if err != nil {
		t.Fatal("projected token payload is not valid base64url")
	}
	var claims struct {
		Audience []string `json:"aud"`
		Subject  string   `json:"sub"`
		Expires  int64    `json:"exp"`
	}
	if err := json.Unmarshal(decoded, &claims); err != nil {
		t.Fatal("projected token claims are invalid")
	}
	if len(claims.Audience) != 1 || claims.Audience[0] != audience {
		t.Fatalf("projected token does not have the sole expected audience %q", audience)
	}
	if claims.Subject != "system:serviceaccount:"+namespace+":"+pod[1] || claims.Expires <= time.Now().Unix() {
		t.Fatal("projected token has the wrong ServiceAccount subject or is expired")
	}

	if os.Getenv("E2E_PARAM_VERIFY_STS") == "true" {
		err := apitest.KubectlCommand(ctx, namespace, "exec", pod[0], "-c", "session-manager", "--",
			"sh", "-ec", `
curl --fail --silent --output /dev/null --max-time 15 \
  --data 'Action=AssumeRoleWithWebIdentity&Version=2011-06-15&RoleSessionName=ccplant-e2e' \
  --data-urlencode "RoleArn=$AWS_ROLE_ARN" \
  --data-urlencode "WebIdentityToken@$AWS_WEB_IDENTITY_TOKEN_FILE" \
  https://sts.amazonaws.com/
`).Run()
		if err != nil {
			t.Fatalf("AWS STS rejected or could not exchange the projected token: %v", err)
		}
	}
}
