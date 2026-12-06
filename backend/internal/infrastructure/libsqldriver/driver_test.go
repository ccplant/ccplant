package libsqldriver

import (
	"net/url"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestRemoteDSNAddsEscapedAuthToken(t *testing.T) {
	dsn, err := remoteDSN("libsql://db.example.test?keep=value", "token +/?")
	require.NoError(t, err)
	u, err := url.Parse(dsn)
	require.NoError(t, err)
	require.Equal(t, "token +/?", u.Query().Get("authToken"))
	require.Equal(t, "value", u.Query().Get("keep"))
}

func TestRemoteDSNDoesNotAddEmptyAuthToken(t *testing.T) {
	dsn, err := remoteDSN("https://db.example.test", "")
	require.NoError(t, err)
	require.Equal(t, "https://db.example.test", dsn)
}
