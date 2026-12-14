package sessionrunner

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestBindingLegacyPriorityDecodesAsWeight(t *testing.T) {
	var positive Binding
	require.NoError(t, json.Unmarshal([]byte(`{"pool":"legacy","priority":7}`), &positive))
	require.Equal(t, 7, positive.Weight)

	var nonPositive Binding
	require.NoError(t, json.Unmarshal([]byte(`{"pool":"legacy","priority":-1}`), &nonPositive))
	require.Equal(t, 1, nonPositive.Weight)

	encoded, err := json.Marshal(positive)
	require.NoError(t, err)
	require.Contains(t, string(encoded), `"weight":7`)
	require.NotContains(t, string(encoded), `"priority"`)
}

func TestBindingWeightWinsOverLegacyPriority(t *testing.T) {
	var binding Binding
	require.NoError(t, json.Unmarshal([]byte(`{"weight":3,"priority":99}`), &binding))
	require.Equal(t, 3, binding.Weight)
}
