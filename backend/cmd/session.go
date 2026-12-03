package cmd

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"github.com/takutakahashi/agentapi-proxy/pkg/client"
)

type sessionCreateOptions struct {
	endpoint         string
	resumeJSONL      string
	claudeSessionID  string
	message          string
	pool             string
	sessionProfileID string
	scope            string
	teamID           string
	workspaceName    string
	description      string
}

var SessionCmd = newSessionCommand()

func newSessionCommand() *cobra.Command {
	root := &cobra.Command{Use: "session", Short: "Create and manage sessions"}
	opts := &sessionCreateOptions{}
	create := &cobra.Command{
		Use:   "create",
		Short: "Create a session, optionally resuming a local Claude transcript",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runSessionCreate(cmd, opts)
		},
	}
	create.Flags().StringVarP(&opts.endpoint, "endpoint", "e", "", "AgentAPI endpoint URL")
	create.Flags().StringVar(&opts.resumeJSONL, "resume-jsonl", "", "Path to a local Claude JSONL transcript (required)")
	create.Flags().StringVar(&opts.claudeSessionID, "claude-session-id", "", "Claude session ID override when the JSONL does not contain one")
	create.Flags().StringVarP(&opts.message, "message", "m", "", "Initial message sent after the conversation is resumed")
	create.Flags().StringVar(&opts.pool, "pool", "", "Session runner pool")
	create.Flags().StringVar(&opts.sessionProfileID, "session-profile-id", "", "Session profile ID")
	create.Flags().StringVar(&opts.scope, "scope", "user", "Workspace and session scope: user or team")
	create.Flags().StringVar(&opts.teamID, "team-id", "", "Team ID when --scope=team")
	create.Flags().StringVar(&opts.workspaceName, "workspace-name", "", "Name retained for the imported Workspace")
	create.Flags().StringVar(&opts.description, "description", "", "Description retained for the imported Workspace")
	_ = create.MarkFlagRequired("resume-jsonl")
	root.AddCommand(create)
	return root
}

func runSessionCreate(cmd *cobra.Command, opts *sessionCreateOptions) error {
	if opts == nil {
		return fmt.Errorf("session create options are required")
	}
	if opts.scope != "user" && opts.scope != "team" {
		return fmt.Errorf("--scope must be user or team")
	}
	if opts.scope == "team" && strings.TrimSpace(opts.teamID) == "" {
		return fmt.Errorf("--team-id is required when --scope=team")
	}
	transcript, err := os.Open(opts.resumeJSONL)
	if err != nil {
		return fmt.Errorf("open Claude transcript: %w", err)
	}
	defer func() { _ = transcript.Close() }()
	info, err := transcript.Stat()
	if err != nil {
		return fmt.Errorf("inspect Claude transcript: %w", err)
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("claude transcript must be a regular file")
	}

	commandContext := cmd.Context()
	if commandContext == nil {
		commandContext = context.Background()
	}
	endpoint, apiKey, err := resolveCLIConnection(commandContext, opts.endpoint, "")
	if err != nil {
		return err
	}
	api := client.NewClient(endpoint, client.WithAPIKeyAuth(apiKey))
	ctx, cancel := context.WithTimeout(commandContext, 15*time.Minute)
	defer cancel()
	workspace, err := api.ImportClaudeWorkspace(ctx, transcript, filepath.Base(opts.resumeJSONL), client.ImportClaudeWorkspaceRequest{
		Name: opts.workspaceName, Description: opts.description, Scope: opts.scope,
		TeamID: opts.teamID, SessionID: opts.claudeSessionID,
	})
	if err != nil {
		return fmt.Errorf("import Claude transcript: %w", err)
	}
	result, err := api.Start(ctx, &client.StartRequest{
		WorkspaceID: workspace.ID, Scope: opts.scope, TeamID: opts.teamID,
		SessionProfileID: opts.sessionProfileID,
		Params:           &client.StartParams{AgentType: "claude-acp", Pool: opts.pool, Message: opts.message},
	})
	if err != nil {
		return fmt.Errorf("claude transcript was imported as workspace %s, but session creation failed: %w", workspace.ID, err)
	}
	return json.NewEncoder(cmd.OutOrStdout()).Encode(map[string]string{
		"session_id": result.SessionID, "workspace_id": workspace.ID,
	})
}
