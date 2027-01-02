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
	var apply bool
	command := &cobra.Command{
		Use:   "migrate-profile-inputs PROFILE_ID [PROFILE_ID...]",
		Short: "Preview migration of profile environment and MCP inputs to Secrets",
		Args:  cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, ids []string) error {
			for _, id := range ids {
				if id == "" || id == "." || id == ".." || strings.ContainsAny(id, "/\\\r\n\t") {
					return errors.New("invalid profile ID")
				}
			}
			api, err := opts.api()
			if err != nil {
				return err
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
