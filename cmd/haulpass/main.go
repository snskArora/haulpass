package main

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"sync"

	"github.com/spf13/cobra"

	"github.com/snskArora/haulpass/internal/logfile"

	"github.com/snskArora/haulpass/internal/agent"
)

var version = "dev"

// A build without a release tag names itself after its own bytes, so two different local builds never look
// alike and the "target runs another haulpass" warning also works for them.
var stampVersion = sync.OnceFunc(func() {
	if version != "dev" {
		return
	}
	exe, err := os.Executable()
	if err != nil {
		return
	}
	f, err := os.Open(exe)
	if err != nil {
		return
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err == nil {
		version = "dev-" + hex.EncodeToString(h.Sum(nil))[:8]
	}
})

type stdio struct{}

func (stdio) Read(p []byte) (int, error)  { return os.Stdin.Read(p) }
func (stdio) Write(p []byte) (int, error) { return os.Stdout.Write(p) }

func newRoot() *cobra.Command {
	stampVersion()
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
	root.AddCommand(agentCmd(), haulCmd(), configCmd(), tuiCmd(), customsCmd(), importCmd(), housekeepingCmd(), doctorCmd(), pluginCmd(), ledgerCmd())
	return root
}

func main() {
	root := newRoot()
	if path := logfile.Path(); path != "" {
		record(root, path, os.Args[1:])
	}
	err := root.Execute()
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		journal.Line(journalTag, "error: "+err.Error())
	}
	journal.Close()
	if err != nil {
		os.Exit(1)
	}
}

func agentCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "agent",
		Short: "The receiving side: \"agent install\" puts it on a target; bare, it serves one stream (started over SSH)",
		Args:  cobra.NoArgs,
		RunE: func(*cobra.Command, []string) error {
			return agent.Serve(stdio{}, agent.Options{Version: version})
		},
	}
	cmd.AddCommand(installCmd(), adoptCmd(), probeCmd())
	return cmd
}
