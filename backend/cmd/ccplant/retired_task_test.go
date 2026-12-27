package main

import (
	"testing"

	"github.com/spf13/cobra"
)

func TestRetiredTaskCommands(t *testing.T) {
	var check func(*cobra.Command)
	check = func(c *cobra.Command) {
		for _, name := range append([]string{c.Name()}, c.Aliases...) {
			switch name {
			case "task", "tasks", "task-group", "task-groups":
				t.Errorf("retired command %s", c.CommandPath())
			}
		}
		for _, sub := range c.Commands() {
			check(sub)
		}
	}
	check(rootCmd)
}
