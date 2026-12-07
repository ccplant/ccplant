package controllers

import "testing"

func TestSlackAttachableStatusNormalizesStable(t *testing.T) {
	for _, status := range []string{"creating", "starting", "active", "running", "stable"} {
		if !slackAttachableStatus(status) {
			t.Fatalf("status %q must remain attachable", status)
		}
	}
	for _, status := range []string{"suspended", "terminated", "error", "bogus"} {
		if slackAttachableStatus(status) {
			t.Fatalf("status %q must not be attachable", status)
		}
	}
}
