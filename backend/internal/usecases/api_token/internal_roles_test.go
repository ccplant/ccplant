package api_token

import (
	"errors"
	"testing"
)

func TestTriggerExecutorIsNotAnAPITokenRole(t *testing.T) {
	var catalog *RoleCatalog
	permissions, err := catalog.expand(t.Context(), []string{"trigger-executor"})
	if !errors.Is(err, ErrUnknownAPITokenRole) || len(permissions) != 0 {
		t.Fatalf("internal role expanded to %v, err = %v", permissions, err)
	}
}
