package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/snskArora/haulpass/internal/audit"
	"github.com/snskArora/haulpass/internal/config"
	"github.com/snskArora/haulpass/plugin"
)

// probeCmd is the target's half of doctor.
func probeCmd() *cobra.Command {
	var root, hash, ledgerName, dest string
	var require []string
	cmd := &cobra.Command{
		Use: "probe", Hidden: true, Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return json.NewEncoder(cmd.OutOrStdout()).Encode(audit.Library{Root: root, Hash: hash, Ledger: ledgerName}.Probe(require, dest))
		},
	}
	cmd.Flags().StringVar(&root, "root", "", "")
	cmd.Flags().StringVar(&hash, "hash", "sha256", "")
	cmd.Flags().StringVar(&ledgerName, "ledger", "", "")
	cmd.Flags().StringVar(&dest, "dest", "", "")
	cmd.Flags().StringArrayVar(&require, "require", nil, "")
	return cmd
}

func doctorCmd() *cobra.Command {
	var profile string
	var acceptNew bool
	cmd := &cobra.Command{
		Use:   "doctor [--profile name | --to user@host --root /path]",
		Short: "Check that a profile is ready: plugins, connection, agent version, root, required paths, free space, ledger",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			out := cmd.OutOrStdout()
			failed := 0
			say := func(ok bool, what, detail string) {
				mark := "ok   "
				if !ok {
					mark = "FAIL "
					failed++
				}
				fmt.Fprintf(out, "%s %-14s %s\n", mark, what, detail)
			}
			s, err := settings(cmd, profile)
			if err != nil {
				say(false, "settings", err.Error())
				return errors.New("1 check failed")
			}
			say(true, "settings", fmt.Sprintf("%s:%s, ledger hash %s", *s.To, *s.Root, text(s.Hash, "sha256")))
			for _, entry := range s.Plugins {
				if !config.IsPluginPath(entry) {
					_, err := plugin.New(entry)
					say(err == nil, "plugin", func() string {
						if err != nil {
							return err.Error()
						}
						return entry + ", built in"
					}())
					continue
				}
				p, err := plugin.Load(entry, plugin.Options{Version: version})
				if err != nil {
					say(false, "plugin", strings.TrimPrefix(err.Error(), "plugin "))
					continue
				}
				say(true, "plugin", entry+": "+p.Describe())
				p.Close()
			}
			var h audit.Health
			if *s.To == "local" {
				h = library(s).Probe(s.RequirePaths, text(s.Dest, ""))
			} else {
				sh, agentPath, err := targetShell(cmd, s, acceptNew)
				if err != nil {
					say(false, "connect", err.Error())
					return errors.New("1 check failed")
				}
				defer sh.Close()
				say(true, "connect", "SSH login works")
				ver, err := sh.Run(shellQuote(agentPath)+" --version", nil)
				ver = strings.TrimSpace(ver)
				switch {
				case err != nil:
					say(false, "agent", "no working haulpass at "+agentPath+" on the target: run \"haulpass agent install\"")
					return errors.New("1 check failed")
				case ver != "haulpass version "+version:
					say(false, "agent", fmt.Sprintf("the target has %q, this is %q: run \"haulpass agent upgrade\"", ver, "haulpass version "+version))
				default:
					say(true, "agent", ver)
				}
				line := shellQuote(agentPath) + " agent probe --root " + shellQuote(*s.Root) + " --hash " + shellQuote(text(s.Hash, "sha256"))
				if l := text(s.Ledger, ""); l != "" {
					line += " --ledger " + shellQuote(l)
				}
				if d := text(s.Dest, ""); d != "" {
					line += " --dest " + shellQuote(d)
				}
				for _, p := range s.RequirePaths {
					line += " --require " + shellQuote(p)
				}
				res, err := sh.Run(line, nil)
				if err != nil || json.Unmarshal([]byte(res), &h) != nil {
					say(false, "probe", fmt.Sprintf("the agent could not inspect the library (%v): it may be too old, run \"haulpass agent upgrade\"", err))
					return fmt.Errorf("%d checks failed", failed)
				}
				if timer, terr := sh.Run("systemctl --user list-timers --all --no-legend 'haulpass-*' 2>/dev/null | wc -l", nil); terr == nil && strings.TrimSpace(timer) != "0" {
					say(true, "timer", strings.TrimSpace(timer)+" housekeeping timer(s) installed")
				} else {
					say(true, "timer", "no housekeeping timer (optional: \"haulpass agent install --timer\")")
				}
			}
			report(say, s, h)
			if failed > 0 {
				return fmt.Errorf("%d checks failed", failed)
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&profile, "profile", "", "profile to use")
	settingFlags(cmd)
	cmd.Flags().BoolVar(&acceptNew, "accept-new-host-key", false, "record the key of a host not yet in known_hosts")
	return cmd
}

func report(say func(bool, string, string), s config.Settings, h audit.Health) {
	if h.RootError != "" {
		say(false, "root", h.RootError)
		return
	}
	say(true, "root", *s.Root+" exists")
	if len(s.RequirePaths) > 0 {
		say(len(h.Missing) == 0, "required paths", func() string {
			if len(h.Missing) == 0 {
				return "all " + fmt.Sprint(len(s.RequirePaths)) + " present"
			}
			return "missing: " + strings.Join(h.Missing, ", ")
		}())
	}
	min := size(s.MinFree)
	at := h.FreeAt
	if at == "" {
		// an agent from before the field measures at the root
		at = *s.Root
	}
	say(h.Free >= min, "free space", fmt.Sprintf("%s free on the filesystem that holds %s, %s must stay free", human(h.Free), at, human(min)))
	say(true, "ledger", fmt.Sprintf("%s with %d files", h.Ledger, h.Entries))
	if h.Busy {
		say(true, "lock", "a transfer is running on this root right now")
	}
	switch {
	case h.LastVerify == 0:
		say(true, "last verify", "never (run \"haulpass customs\")")
	default:
		say(h.LastBad == 0, "last verify", fmt.Sprintf("%s, %d problems", time.Unix(h.LastVerify, 0).Format("2006-01-02 15:04"), h.LastBad))
	}
}
