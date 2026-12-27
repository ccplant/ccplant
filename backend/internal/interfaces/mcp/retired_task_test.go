package mcp

import (
	"context"
	"strings"
	"testing"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/require"
)

func TestRetiredTaskTools(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	server := NewMCPServer(nil, nil, nil, "user", nil, "", "", &sdk.ServerOptions{})
	server.resourceRequester = stubResourceRequester{}
	server.RegisterTools()
	a, b := sdk.NewInMemoryTransports()
	ss, err := server.server.Connect(ctx, a, nil)
	require.NoError(t, err)
	defer func() { require.NoError(t, ss.Close()) }()
	client := sdk.NewClient(&sdk.Implementation{Name: "test", Version: "1"}, nil)
	cs, err := client.Connect(ctx, b, nil)
	require.NoError(t, err)
	defer func() { require.NoError(t, cs.Close()) }()
	var names []string
	for tool, err := range cs.Tools(ctx, nil) {
		require.NoError(t, err)
		require.NotContains(t, strings.ToLower(tool.Name), "task")
		names = append(names, tool.Name)
	}
	require.Contains(t, names, "list_sessions")
}
