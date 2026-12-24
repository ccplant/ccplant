package cmd

import (
	"encoding/json"
	"errors"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
)

const kvStoreEnvAnnotation = "kv-store-env"

func kvStoreEnvString(cmd *cobra.Command, target *string, name, env, usage string) {
	cmd.Flags().StringVar(target, name, "", usage)
	cmd.Flags().Lookup(name).Annotations = map[string][]string{kvStoreEnvAnnotation: {env}}
}

func resolveKVStoreEnvironment(cmd *cobra.Command) {
	cmd.Flags().VisitAll(func(flag *pflag.Flag) {
		if env := flag.Annotations[kvStoreEnvAnnotation]; !flag.Changed && len(env) != 0 {
			// Set the value without marking the flag as explicitly supplied.
			_ = flag.Value.Set(os.Getenv(env[0]))
		}
	})
}

func protectKVStoreCommand(cmd *cobra.Command) *cobra.Command {
	run := cmd.RunE
	cmd.RunE = func(cmd *cobra.Command, args []string) error {
		cmd.SilenceUsage = true
		resolveKVStoreEnvironment(cmd)
		err := run(cmd, args)
		if err == nil {
			return nil
		}
		return redactKVStoreError(cmd, err)
	}
	return cmd
}

func redactKVStoreError(cmd *cobra.Command, err error) error {
	var secrets []string
	add := func(value string) {
		if value == "" {
			return
		}
		quoted := strconv.Quote(value)
		secrets = append(secrets, value, url.QueryEscape(value), url.PathEscape(value), quoted[1:len(quoted)-1])
	}
	inspect := func(name, value string) {
		if value == "" {
			return
		}
		switch {
		case strings.HasSuffix(name, "-url"):
			add(value)
			if parsed, parseErr := url.Parse(value); parseErr == nil {
				if password, ok := parsed.User.Password(); ok {
					add(password)
				}
				for _, values := range parsed.Query() {
					for _, item := range values {
						add(item)
					}
				}
			}
			// PostgreSQL also accepts keyword/value DSNs and password files.
			if !strings.Contains(value, "://") || strings.HasPrefix(value, "postgres") {
				if cfg, parseErr := pgconn.ParseConfig(value); parseErr == nil {
					add(cfg.Password)
				}
			}
		case strings.HasSuffix(name, "-keys") || strings.HasSuffix(name, "-keys-json"):
			add(value)
			var keys map[string]string
			if json.Unmarshal([]byte(value), &keys) == nil {
				for _, key := range keys {
					add(key)
				}
			}
		case strings.HasSuffix(name, "-token"), name == "pgpassword":
			add(strings.TrimSpace(value))
			add(value)
		}
	}
	cmd.Flags().VisitAll(func(flag *pflag.Flag) {
		inspect(flag.Name, flag.Value.String())
	})
	// Backfill can select either store from the environment without flags.
	for _, entry := range os.Environ() {
		name, value, _ := strings.Cut(entry, "=")
		if name == "PGPASSWORD" || strings.HasPrefix(name, "AGENTAPI_KV_") ||
			strings.HasPrefix(name, "AGENTAPI_USAGE_") || strings.HasPrefix(name, "AGENTAPI_SESSION_COUNT_") {
			inspect(strings.ReplaceAll(strings.ToLower(name), "_", "-"), value)
		}
	}
	slices.SortFunc(secrets, func(a, b string) int { return len(b) - len(a) })
	replacements := make([]string, 0, len(secrets)*2)
	for _, secret := range secrets {
		replacements = append(replacements, secret, "[redacted]")
	}
	message := err.Error()
	if safe := strings.NewReplacer(replacements...).Replace(message); safe != message {
		return errors.New(safe)
	}
	return err
}
