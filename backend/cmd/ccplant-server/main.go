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
	if err := commands.ServerCmd.Execute(); err != nil {
		log.Printf("Fatal error executing server: %v", err)
		os.Exit(1)
	}
}
