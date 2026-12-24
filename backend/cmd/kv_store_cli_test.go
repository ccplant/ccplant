package cmd

import (
	"bytes"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/spf13/cobra"
)

func TestKVStoreCLISecretOutput(t *testing.T) {
	const password = "fixture-password-123"
	const token = "fixture-token-456"
	const key = "fixture-key-789"
	dsn := "postgres://fixture:" + password + "@127.0.0.1:1/fixture?sslmode=disable"
	constructors := []func() *cobra.Command{
		newKVStoreMigrateCommand, newKVStoreVerifyCommand, newKVStoreBackfillSecretCommand, newKVStoreRotateKeyCommand,
	}
	// Construct before populating the environment, as the server's init does.
	for _, constructor := range constructors {
		for _, args := range [][]string{{"--help"}, {"--unknown"}, nil} {
			command := constructor()
			t.Run(command.Name()+"/"+strings.Join(args, " "), func(t *testing.T) {
				t.Setenv("AGENTAPI_KV_STORE_PRIMARY_BACKEND", "postgres-encrypted")
				t.Setenv("AGENTAPI_KV_STORE_SECONDARY_BACKEND", "postgres-encrypted")
				t.Setenv("AGENTAPI_KV_STORE_BACKEND", "postgres-encrypted")
				for _, prefix := range []string{"AGENTAPI_KV_STORE_PRIMARY_", "AGENTAPI_KV_STORE_SECONDARY_", "AGENTAPI_KV_STORE_"} {
					t.Setenv(prefix+"DATABASE_URL", dsn)
					t.Setenv(prefix+"AUTH_TOKEN", token)
				}
				t.Setenv("AGENTAPI_KV_ENCRYPTION_KEYS", `{"fixture":"`+key+`"}`)
				t.Setenv("AGENTAPI_KV_STORE_PRIMARY_ENCRYPTION_KEYS", `{"fixture":"`+key+`"}`)
				t.Setenv("AGENTAPI_KV_STORE_SECONDARY_ENCRYPTION_KEYS", `{"fixture":"`+key+`"}`)
				if len(args) == 0 && command.Name() == "backfill-secret" {
					args = []string{"--from=primary", "--to=secondary", "fixture"}
				}
				var output bytes.Buffer
				root := &cobra.Command{Use: "ccplant-server"}
				root.SetOut(&output)
				root.SetErr(&output)
				root.AddCommand(command)
				root.SetArgs(append([]string{command.Name()}, args...))
				err := root.Execute()
				if (err == nil) != (len(args) > 0 && args[0] == "--help") {
					t.Fatal("unexpected command exit status")
				}
				if strings.Contains(output.String(), "Usage:") != (len(args) > 0 && strings.HasPrefix(args[0], "--") && args[0] != "--from=primary") {
					t.Fatal("unexpected usage output")
				}
				for _, secret := range []string{dsn, password, token, key} {
					if strings.Contains(output.String()+fmt.Sprint(err), secret) {
						t.Fatal("command disclosed a configured secret")
					}
				}
			})
		}
	}
}

func TestKVStoreCLIProtectsDriverError(t *testing.T) {
	command := &cobra.Command{
		Use: "fixture",
		RunE: func(_ *cobra.Command, _ []string) error {
			return errors.New(`COPY failed: fixture/p%40ss, p@ss, original-token, original-key`)
		},
	}
	var dsn, token string
	kvStoreEnvString(command, &dsn, "database-url", "AGENTAPI_KV_STORE_DATABASE_URL", "database URL")
	kvStoreEnvString(command, &token, "auth-token", "AGENTAPI_KV_STORE_AUTH_TOKEN", "token")
	protectKVStoreCommand(command)
	t.Setenv("AGENTAPI_KV_STORE_DATABASE_URL", "postgres://fixture:p%40ss@localhost/test")
	t.Setenv("AGENTAPI_KV_STORE_AUTH_TOKEN", "overridden-token")
	t.Setenv("AGENTAPI_KV_ENCRYPTION_KEYS", `{"fixture":"original-key"}`)
	command.SetArgs([]string{"--auth-token=original-token"})
	command.SetErr(&bytes.Buffer{})
	if err := command.Execute(); err == nil || err.Error() != "COPY failed: fixture/[redacted], [redacted], [redacted], [redacted]" {
		t.Fatal("COPY error was not redacted")
	}
	if dsn == "" || token != "original-token" {
		t.Fatal("flag did not override the environment")
	}
}
