package main

import (
	"fmt"
	"os"

	"github.com/spf13/cobra"

	"github.com/snskArora/haulpass/internal/agent"
)

var version = "dev"

type stdio struct{}

func (stdio) Read(p []byte) (int, error)  { return os.Stdin.Read(p) }
func (stdio) Write(p []byte) (int, error) { return os.Stdout.Write(p) }

func newRoot() *cobra.Command {
	root := &cobra.Command{
		Use:           "haulpass",
		Short:         "File sync with a customs desk. Haul -> verify -> record. No pass, no stamp.",
		Version:       version,
		SilenceUsage:  true,
		SilenceErrors: true,
		Args:          cobra.NoArgs,
		RunE:          func(cmd *cobra.Command, _ []string) error { return runTUI(cmd, "", false) },
	}
	root.PersistentFlags().String("config", "", "config file (default: see \"haulpass config path\")")
	root.AddCommand(agentCmd(), haulCmd(), configCmd(), tuiCmd())
	return root
}

func main() {
	if err := newRoot().Execute(); err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
}

func agentCmd() *cobra.Command {
	return &cobra.Command{
		Use:    "agent",
		Short:  "Serve one stream on stdin and stdout (started by the client over SSH)",
		Hidden: true,
		Args:   cobra.NoArgs,
		RunE: func(*cobra.Command, []string) error {
			return agent.Serve(stdio{}, agent.Options{Version: version})
		},
	}
}
