package repositories

import (
	"bytes"
	"log"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"
)

func TestShareInventoryBoundary(t *testing.T) {
	now := time.Now()
	later := now.Add(time.Nanosecond)
	data := &shareDataJSON{
		Shares: map[string]*shareJSON{
			"a": {Token: "a", SessionID: "1", ExpiresAt: &now},
			"b": {Token: "b", SessionID: "2", ExpiresAt: &later},
			"c": {Token: "c", SessionID: "3", Mode: "read_write", ExpiresAt: &now},
		},
		SessionToToken: map[string]string{"1": "a", "2": "b", "3": "c"},
	}
	expired, counts, ok := inspectShares(data, now)
	require.True(t, ok)
	require.ElementsMatch(t, []string{"a", "c"}, expired)
	require.Equal(t, shareInventory{expired: 1, unexpired: 1, current: 1}, counts)
}

func TestShareInventoryCleanupLog(t *testing.T) {
	var output bytes.Buffer
	defer log.SetOutput(log.Writer())
	defer log.SetFlags(log.Flags())
	defer log.SetPrefix(log.Prefix())
	log.SetOutput(&output)
	log.SetFlags(0)
	log.SetPrefix("")
	cleanup := func(raw string) int {
		t.Helper()
		output.Reset()
		secret := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: ShareSecretName, Namespace: "test"}, Data: map[string][]byte{ShareConfigMapDataKey: []byte(raw)}}
		repo := NewKubernetesShareRepository(fake.NewSimpleClientset(secret), "test")
		n, err := repo.CleanupExpired()
		require.NoError(t, err)
		return n
	}
	n := cleanup(`{"shares":{
 "old":{"token":"old","session_id":"private","expires_at":"2000-01-01T00:00:00Z"},
 "new":{"token":"new","session_id":"private","created_by":"owner"},
 "live":{"token":"live","session_id":"another","expires_at":"2099-01-01T00:00:00Z"},
 "current":{"token":"current","session_id":"third","mode":"read_only","team_id":"team"}},
 "session_to_token":{"private":"new","another":"live","third":"current"}}`)
	require.Equal(t, 1, n)
	require.Equal(t, "[SHARE_INVENTORY] legacy_unexpired=1 legacy_no_expiry=1 legacy_expired=1 current_settings=1\n", output.String())
	cleanup(`{"shares":{},"session_to_token":{}}`)
	require.Equal(t, "[SHARE_INVENTORY] legacy_unexpired=0 legacy_no_expiry=0 legacy_expired=0 current_settings=0\n", output.String())
	for _, raw := range []string{
		`private-invalid`, `{}`,
		`{"shares":{"a":null},"session_to_token":{"1":"a"}}`,
		`{"shares":{"a":{"token":"b","session_id":"1"}},"session_to_token":{"1":"a"}}`,
		`{"shares":{"a":{"token":"a","session_id":"1"}},"session_to_token":{"1":"b"}}`,
		`{"shares":{"a":{"token":"a","session_id":"1","mode":"unknown"}},"session_to_token":{"1":"a"}}`,
		`{"shares":{},"session_to_token":{"1":"a"}}`,
	} {
		cleanup(raw)
		require.Empty(t, output.String())
	}
	n = cleanup(`{"shares":{"a":{"token":"a","session_id":"1","expires_at":"2000-01-01T00:00:00Z"}},"session_to_token":{"1":"missing"}}`)
	require.Equal(t, 1, n)
	require.Empty(t, output.String())
}
