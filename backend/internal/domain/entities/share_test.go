package entities

import (
	"testing"
	"time"
)

func TestSessionShareExpirationBoundary(t *testing.T) {
	expiresAt := time.Unix(1_700_000_000, 0)
	share := NewSessionShareWithToken("token", "session", "user", expiresAt.Add(-time.Hour), &expiresAt)
	if share.IsExpiredAt(expiresAt.Add(-time.Nanosecond)) {
		t.Fatal("share expired before its deadline")
	}
	if !share.IsExpiredAt(expiresAt) {
		t.Fatal("share must expire at the exact deadline")
	}
}
