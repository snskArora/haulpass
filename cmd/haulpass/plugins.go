package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/spf13/cobra"
	"golang.org/x/term"

	"github.com/snskArora/haulpass/internal/config"
	"github.com/snskArora/haulpass/plugin"
	"github.com/snskArora/haulpass/plugins/hook"
)

type pluginSet []plugin.Plugin

// loadPlugins builds what a profile asks for: its plugins, and the built-in hook when after_haul is set.
// Everything is configured here, before any transfer, so a mistake stops the run early. A plugin named by a
// path is a program, started here and running until the set is closed.
func loadPlugins(s config.Settings, ask plugin.Asker) (set pluginSet, err error) {
	defer func() {
		if err != nil {
			set.close()
			set = nil
		}
	}()
	add := func(p plugin.Plugin, settings map[string]string) error {
		for _, other := range set {
			if other.Name() == p.Name() {
				set = append(set, p)
				return fmt.Errorf("two plugins of this profile are named %s; they would share one settings section", p.Name())
			}
		}
		set = append(set, p)
		if c, ok := p.(plugin.Configurer); ok {
			if err := c.Configure(settings, ask); err != nil {
				return fmt.Errorf("plugin %s: %w", p.Name(), err)
			}
		}
		return nil
	}
	for _, name := range s.Plugins {
		var p plugin.Plugin
		if config.IsPluginPath(name) {
			p, err = plugin.Load(name, plugin.Options{Version: version, Log: func(line string) { journal.Line("plugin", strings.TrimPrefix(line, "plugin ")) }})
		} else {
			p, err = plugin.New(name)
		}
		if err != nil {
			return set, err
		}
		if err = add(p, s.Plugin[p.Name()]); err != nil {
			return set, err
		}
	}
	if cmd := text(s.AfterHaul, ""); cmd != "" {
		p, err := plugin.New(hook.Name)
		if err == nil {
			err = add(p, map[string]string{"command": cmd})
		}
		if err != nil {
			return set, err
		}
	}
	return set, nil
}

// close ends the plugins that are programs.
func (set pluginSet) close() {
	for _, p := range set {
		if c, ok := p.(io.Closer); ok {
			_ = c.Close()
		}
	}
}

// alive is false once a plugin that is a program has stopped.
func (set pluginSet) alive() bool {
	for _, p := range set {
		if a, ok := p.(interface{ Alive() bool }); ok && !a.Alive() {
			return false
		}
	}
	return true
}

// afterHaul runs every plugin that wants to know a haul finished. A plugin's failure is reported, never fatal:
// the files are already stamped.
func (set pluginSet) afterHaul(ctx context.Context, r plugin.Report) []string {
	var lines []string
	for _, p := range set {
		a, ok := p.(plugin.AfterHauler)
		if !ok {
			continue
		}
		note, err := a.AfterHaul(ctx, r)
		switch {
		case err != nil:
			lines = append(lines, "warning  plugin "+p.Name()+": "+err.Error())
		case note != "":
			lines = append(lines, "plugin  "+p.Name()+"  "+note)
		}
	}
	return lines
}

func terminalAsker(question string, secret bool) (string, error) {
	if !term.IsTerminal(int(os.Stdin.Fd())) {
		return "", errors.New("cannot ask (" + question + "): not a terminal")
	}
	fmt.Fprint(os.Stderr, question+": ")
	if secret {
		b, err := term.ReadPassword(int(os.Stdin.Fd()))
		fmt.Fprintln(os.Stderr)
		return string(b), err
	}
	line, err := bufio.NewReader(os.Stdin).ReadString('\n')
	return strings.TrimSpace(line), err
}

// sessionPlugins keeps each profile's configured plugins for the life of the interface, so a secret is asked once.
type sessionPlugins struct {
	// turn lets one haul's plugins finish before the next haul's start.
	turn   sync.Mutex
	mu     sync.Mutex
	sets   map[string]pluginSet
	closed bool
}

func (sp *sessionPlugins) after(s config.Settings, profile string, r plugin.Report) []string {
	sp.turn.Lock()
	defer sp.turn.Unlock()
	sp.mu.Lock()
	set, ok := sp.sets[profile]
	if ok && !set.alive() {
		// a plugin that stopped is started again for this haul; what it had asked the user is gone with it
		delete(sp.sets, profile)
		ok = false
		defer set.close()
	}
	closed := sp.closed
	sp.mu.Unlock()
	if closed {
		return nil
	}
	if !ok {
		var err error
		set, err = loadPlugins(s, func(q string, _ bool) (string, error) {
			return "", errors.New("it needs an answer (" + q + "): start haulpass with --profile " + profile + " to be asked")
		})
		if err != nil {
			return []string{"warning  " + err.Error()}
		}
		sp.mu.Lock()
		if sp.closed {
			sp.mu.Unlock()
			set.close()
			return nil
		}
		sp.sets[profile] = set
		sp.mu.Unlock()
	}
	return set.afterHaul(context.Background(), r)
}

// close stops every plugin, also one that is in the middle of a call.
func (sp *sessionPlugins) close() {
	sp.mu.Lock()
	defer sp.mu.Unlock()
	sp.closed = true
	for name, set := range sp.sets {
		set.close()
		delete(sp.sets, name)
	}
}

func pluginCmd() *cobra.Command {
	cmd := &cobra.Command{Use: "plugin", Short: "List the built-in plugins and check a plugin program"}
	cmd.AddCommand(&cobra.Command{
		Use: "list", Short: "Show the plugins built into this haulpass", Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			out := cmd.OutOrStdout()
			fmt.Fprintln(out, "built in: "+strings.Join(plugin.Names(), ", "))
			fmt.Fprintf(out, "programs: any executable that speaks plugin protocol %d; name its absolute path in a profile's plugins\n", plugin.Protocol)
			return nil
		},
	})
	cmd.AddCommand(&cobra.Command{
		Use:   "check <program>",
		Short: "Start a plugin program, shake hands with it and stop it again",
		Long: `Start a plugin program, shake hands with it and stop it again.

It shows the name the plugin gives itself, the protocol version and transport it chose and the calls it
answers. Nothing is configured and no haul is reported, so the plugin is not asked to do any work.`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			path, err := filepath.Abs(args[0])
			if err != nil {
				return err
			}
			errOut := cmd.ErrOrStderr()
			p, err := plugin.Load(path, plugin.Options{Version: version, Log: func(line string) { fmt.Fprintln(errOut, line) }})
			if err != nil {
				return err
			}
			defer p.Close()
			fmt.Fprintln(cmd.OutOrStdout(), p.Describe())
			return nil
		},
	})
	return cmd
}
