package resourcelabel

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestParseSelectorAndMatches(t *testing.T) {
	selector, err := ParseSelector([]string{"ccplant.io/addon=review", "env=prod"})
	require.NoError(t, err)
	require.True(t, Matches(map[string]string{"ccplant.io/addon": "review", "env": "prod", "extra": "ok"}, selector))
	require.False(t, Matches(map[string]string{"ccplant.io/addon": "review", "env": "dev"}, selector))
}

func TestParseSelectorRejectsAmbiguousAndInvalidValues(t *testing.T) {
	_, err := ParseSelector([]string{"env=prod", "env=dev"})
	require.Error(t, err)
	_, err = ParseSelector([]string{"missing-separator"})
	require.Error(t, err)
	require.Error(t, Validate(map[string]string{"bad key": "value"}))
}
