package cmd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/spf13/cobra"
)

type migrationResult struct {
	Profile string `json:"profile"`
	Inputs  int    `json:"inputs"`
	Applied bool   `json:"applied"`
	Error   string `json:"error,omitempty"`
}

func newMigrateProfileInputsCommand(opts *adminOptions) *cobra.Command {
	var apply, all, includeTeams bool
	command := &cobra.Command{
		Use:   "migrate-profile-inputs (--all | PROFILE_ID [PROFILE_ID...])",
		Short: "Preview migration of profile and MCP inputs and consolidation of generated profile environment Secrets",
		RunE: func(cmd *cobra.Command, ids []string) error {
			if all == (len(ids) > 0) {
				return errors.New("specify either --all or one or more profile IDs")
			}
			if includeTeams && !all {
				return errors.New("--include-teams requires --all")
			}
			api, err := opts.api()
			if err != nil {
				return err
			}
			if all {
				ids, err = api.profileMigrationIDs(cmd.Context(), includeTeams)
				if err != nil {
					return err
				}
				if len(ids) == 0 && !opts.json {
					cmd.Println("No matching profiles")
				}
			}
			for _, id := range ids {
				if id == "" || id == "." || id == ".." || strings.ContainsAny(id, "/\\\r\n\t") {
					return errors.New("invalid profile ID")
				}
			}
			results := make([]migrationResult, 0, len(ids))
			failed := 0
			for _, id := range ids {
				result := migrationResult{Profile: id}
				if err := api.migrateInputs(cmd.Context(), id, apply, &result); err != nil {
					result.Error = err.Error()
					failed++
				}
				results = append(results, result)
			}
			if opts.json {
				if err := writeJSON(cmd.OutOrStdout(), results); err != nil {
					return err
				}
			} else {
				for _, r := range results {
					status := "preview"
					switch {
					case r.Error != "":
						status = r.Error
					case r.Applied:
						status = "migrated"
					case r.Inputs == 0:
						status = "unchanged"
					}
					cmd.Printf("%s\t%s\t%d inputs\n", r.Profile, status, r.Inputs)
				}
			}
			if failed > 0 {
				return fmt.Errorf("migration failed for %d profile(s)", failed)
			}
			return nil
		},
	}
	command.Flags().BoolVar(&all, "all", false, "select all personal profiles of the authenticated user")
	command.Flags().BoolVar(&includeTeams, "include-teams", false, "also select all visible team profiles with --all")
	command.Flags().BoolVar(&apply, "apply", false, "write Secrets and create a new revision for each changed profile")
	return command
}

func (a *adminAPI) migrateInputs(ctx context.Context, id string, apply bool, result *migrationResult) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, a.baseURL+"/session-profiles/"+url.PathEscape(id)+"/migrate-inputs?apply="+strconv.FormatBool(apply), nil)
	if err != nil {
		return errors.New("invalid endpoint")
	}
	if a.apiKey != "" {
		req.Header.Set("Authorization", "Bearer "+a.apiKey)
	}
	resp, err := a.client.Do(req)
	if err != nil {
		return errors.New("request failed")
	}
	defer func() { _ = resp.Body.Close() }()
	// Never echo the response body, including errors from intermediaries.
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	var response struct {
		Inputs  *int  `json:"inputs"`
		Applied *bool `json:"applied"`
	}
	if json.NewDecoder(resp.Body).Decode(&response) != nil || response.Inputs == nil || response.Applied == nil || *response.Inputs < 0 || *response.Applied != (apply && *response.Inputs > 0) {
		return errors.New("invalid migration response")
	}
	result.Inputs, result.Applied = *response.Inputs, *response.Applied
	return nil
}

func (a *adminAPI) profileMigrationIDs(ctx context.Context, includeTeams bool) ([]string, error) {
	var list struct {
		Profiles []struct {
			ID    string `json:"id"`
			Scope string `json:"scope"`
		} `json:"session_profiles"`
	}
	query := url.Values{"scope": {"user"}, "include_available_team_profiles": {strconv.FormatBool(includeTeams)}}
	// List errors may contain response bodies. Do not print those to the terminal.
	if a.get(ctx, "/session-profiles", query, &list) != nil || list.Profiles == nil {
		return nil, errors.New("could not list session profiles")
	}
	seen := make(map[string]bool)
	var ids []string
	for _, p := range list.Profiles {
		// The personal listing also returns enabled team profiles. Legacy personal
		// profiles may have no scope field.
		personal := p.Scope == "" || p.Scope == "user"
		team := includeTeams && p.Scope == "team"
		if !personal && !team {
			continue
		}
		if !seen[p.ID] {
			ids = append(ids, p.ID)
			seen[p.ID] = true
		}
	}
	return ids, nil
}
