package heartbeat

import (
	"net/http"
	"testing"
	"time"
)

func TestManagerBackoff(t *testing.T) {
	var b ManagerBackoff
	now := time.Now()
	for _, minutes := range []int{1, 2, 4, 5, 5} {
		if !b.Ready(now) {
			t.Fatal("expected heartbeat probe")
		}
		b.Observe(http.StatusUnauthorized, now)
		now = now.Add(time.Duration(minutes) * time.Minute)
		if b.Ready(now.Add(-time.Second)) {
			t.Fatal("early heartbeat probe")
		}
	}
	for _, status := range []int{200, 503, 0} {
		b.Observe(status, now)
		if !b.Ready(now) {
			t.Fatal("backoff survived non-auth result")
		}
		b.Observe(http.StatusUnauthorized, now)
		if !b.Ready(now.Add(time.Minute)) {
			t.Fatal("delay did not reset")
		}
	}
}
