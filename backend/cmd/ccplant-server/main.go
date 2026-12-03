package main

import (
	"log"
	"os"
	_ "time/tzdata"

	commands "github.com/takutakahashi/agentapi-proxy/cmd"
	"github.com/takutakahashi/agentapi-proxy/internal/buildinfo"
	_ "github.com/takutakahashi/agentapi-proxy/internal/infrastructure/libsqldriver"
)

func main() {
	commands.ServerCmd.Use = "ccplant-server"
	commands.ServerCmd.Version = buildinfo.Version
	commands.ServerCmd.AddCommand(commands.KVStoreCmd)
	// Existing container orchestrators may still append the old `server`
	// subcommand. The dedicated binary already represents that role, so accept
	// the argument as a compatibility alias during the rollout.
	if len(os.Args) > 1 && os.Args[1] == "server" {
		os.Args = append(os.Args[:1], os.Args[2:]...)
	}
	if err := commands.ServerCmd.Execute(); err != nil {
		log.Printf("Fatal error executing server: %v", err)
		os.Exit(1)
	}
}
