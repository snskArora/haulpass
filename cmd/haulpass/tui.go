package main

import (
	"errors"
	"os"

	"github.com/spf13/cobra"
	"golang.org/x/term"

	"github.com/snskArora/haulpass/internal/agent"
	"github.com/snskArora/haulpass/internal/config"
	"github.com/snskArora/haulpass/internal/transport"
	"github.com/snskArora/haulpass/internal/tui"
)

func tuiCmd() *cobra.Command {
	var profile string
	var acceptNew bool
	cmd := &cobra.Command{
		Use:   "tui [--profile name | --to user@host --root /path]",
		Short: "Browse, select and haul in a full-screen interface (also what plain \"haulpass\" opens)",
		Args:  cobra.NoArgs,
		RunE:  func(cmd *cobra.Command, _ []string) error { return runTUI(cmd, profile, acceptNew) },
	}
	f := cmd.Flags()
	f.StringVar(&profile, "profile", "", "profile to start with")
	for _, field := range config.Fields() {
		f.String(flagName(field.Key), "", field.Question)
	}
	f.BoolVar(&acceptNew, "accept-new-host-key", false, "record the key of a host not yet in known_hosts")
	return cmd
}

func runTUI(cmd *cobra.Command, profile string, acceptNew bool) error {
	if !term.IsTerminal(int(os.Stdout.Fd())) || !term.IsTerminal(int(os.Stdin.Fd())) {
		return errors.New("the interface needs a terminal; use \"haulpass haul\" in scripts")
	}
	s, err := settings(cmd, profile)
	if err != nil {
		return err
	}
	var file *config.File
	if path, perr := configPath(cmd); perr == nil {
		if f, lerr := config.Load(path); lerr == nil {
			file = f
			if profile == "" && !cmd.Flags().Changed("to") {
				profile = f.Default
			}
		}
	}
	first, err := loadPlugins(s, terminalAsker)
	if err != nil {
		return err
	}
	session := &sessionPlugins{sets: map[string]pluginSet{profile: first}}
	defer session.close()
	return tui.Run(tui.Deps{
		AfterHaul: session.after,
		Log:       func(line string) { journal.Line("tui", line) },
		Explain:   func(err error) error { return explain(err, text(s.AgentPath, ".local/bin/haulpass")) },
		Version:   version,
		File:      file,
		Profile:   profile,
		Settings:  s,
		Options:   options,
		Dialer: func(s config.Settings, password func() (string, error)) (transport.Dialer, error) {
			if *s.To == "local" {
				return agent.Local{Options: agent.Options{Version: version}}, nil
			}
			return sshDialer(*s.To, text(s.AgentPath, ".local/bin/haulpass"), text(s.KnownHosts, ""), acceptNew, password)
		},
	})
}
