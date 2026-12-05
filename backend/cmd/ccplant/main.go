package main

import (
	"log"
	"os"
	_ "time/tzdata"

	"github.com/spf13/cobra"
	commands "github.com/takutakahashi/agentapi-proxy/cmd"
	"github.com/takutakahashi/agentapi-proxy/internal/buildinfo"
)

var rootCmd = &cobra.Command{
	Use:               "ccplant",
	Short:             "CCPlant command line interface",
	Version:           buildinfo.Version,
	PersistentPreRunE: commands.RunAutomaticUpdate,
}

func init() {
	rootCmd.AddCommand(commands.ExecutorServerCmd)
	rootCmd.AddCommand(commands.ExecutorClientCmd)
	rootCmd.AddCommand(commands.WorkerCmd)
	rootCmd.AddCommand(commands.SessionManagerCmd)
	rootCmd.AddCommand(commands.HelpersCmd)
	rootCmd.AddCommand(commands.ClientCmd)
	rootCmd.AddCommand(commands.SessionCmd)
	rootCmd.AddCommand(commands.AgentProvisionerCmd)
	rootCmd.AddCommand(commands.NativeSessionManagerCmd)
	rootCmd.AddCommand(commands.NativeCmd)
	rootCmd.AddCommand(commands.OneshotCmd)
	rootCmd.AddCommand(commands.AcpServerCmd)
	rootCmd.AddCommand(commands.DoctorCmd)
	rootCmd.AddCommand(commands.ControlPlaneCmd)
	rootCmd.AddCommand(commands.HelmCmd)
	rootCmd.AddCommand(commands.CodexAuthWorkerCmd)
	rootCmd.AddCommand(commands.AntigravityAuthWorkerCmd)
	rootCmd.AddCommand(commands.AdminCmd)
	rootCmd.AddCommand(commands.VersionCmd)
	rootCmd.AddCommand(commands.UpdateCmd)
}

func main() {
	if args, ok := commands.ExecutorClientArgsForBasename(os.Args); ok {
		os.Args = append([]string{"ccplant", "executor-client"}, args...)
		rootCmd.SilenceErrors = true
		rootCmd.SilenceUsage = true
	}
	if err := rootCmd.Execute(); err != nil {
		if code, ok := commands.ExecutorExitCode(err); ok {
			os.Exit(code)
		}
		log.Printf("Fatal error executing command: %v", err)
		os.Exit(1)
	}
}
