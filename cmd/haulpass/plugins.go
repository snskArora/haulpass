package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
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
// Everything is configured here, before any transfer, so a mistake stops the run early.
func loadPlugins(s config.Settings, ask plugin.Asker) (pluginSet, error) {
	var set pluginSet
	configure := func(p plugin.Plugin, settings map[string]string) error {
		if c, ok := p.(plugin.Configurer); ok {
			if err := c.Configure(settings, ask); err != nil {
				return fmt.Errorf("plugin %s: %w", p.Name(), err)
			}
		}
		set = append(set, p)
		return nil
	}
	for _, name := range s.Plugins {
		var p plugin.Plugin
		var err error
		if strings.HasPrefix(name, "/") {
			p, err = plugin.Load(name)
		} else {
			p, err = plugin.New(name)
		}
		if err != nil {
			return nil, err
		}
		if err := configure(p, s.Plugin[p.Name()]); err != nil {
			return nil, err
		}
	}
	if cmd := text(s.AfterHaul, ""); cmd != "" {
		p, err := plugin.New(hook.Name)
		if err == nil {
			err = configure(p, map[string]string{"command": cmd})
		}
		if err != nil {
			return nil, err
		}
	}
	return set, nil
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
	mu   sync.Mutex
	sets map[string]pluginSet
}

func (sp *sessionPlugins) after(s config.Settings, profile string, r plugin.Report) []string {
	sp.mu.Lock()
	set, ok := sp.sets[profile]
	sp.mu.Unlock()
	if !ok {
		var err error
		set, err = loadPlugins(s, func(q string, _ bool) (string, error) {
			return "", errors.New("it needs an answer (" + q + "): start haulpass with --profile " + profile + " to be asked")
		})
		if err != nil {
			return []string{"warning  " + err.Error()}
		}
		sp.mu.Lock()
		sp.sets[profile] = set
		sp.mu.Unlock()
	}
	return set.afterHaul(context.Background(), r)
}

func pluginCmd() *cobra.Command {
	cmd := &cobra.Command{Use: "plugin", Short: "List plugins and build run-time ones"}
	cmd.AddCommand(&cobra.Command{
		Use: "list", Short: "Show the plugins built into this haulpass and whether it can load .so files", Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			out := cmd.OutOrStdout()
			fmt.Fprintln(out, "built in: "+strings.Join(plugin.Names(), ", "))
			if plugin.CanLoad {
				fmt.Fprintln(out, "run-time plugins: supported; name the absolute path of the .so in a profile's plugins")
			} else {
				fmt.Fprintln(out, "run-time plugins: not supported by this build (needs the plugin flavour on Linux or macOS)")
			}
			return nil
		},
	})
	var output string
	build := &cobra.Command{
		Use:   "build <package>",
		Short: "Build a run-time plugin (.so) from a Go package, with the Go toolchain on this machine",
		Long: `Build a run-time plugin (.so) from a Go package, with the Go toolchain on this machine.

Run it inside the plugin's Go module, for example "haulpass plugin build ./jellyfin". Go only loads a plugin
built against the same haulpass source, with the same Go version and flags, as the haulpass that loads it:
point the plugin's go.mod at the haulpass tree this binary was built from ("go build -o haulpass
./cmd/haulpass", with a C compiler present).`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if output == "" {
				output = strings.TrimRight(args[0], "/")
				output = output[strings.LastIndex(output, "/")+1:] + ".so"
			}
			c := exec.CommandContext(cmd.Context(), "go", "build", "-buildmode=plugin", "-o", output, args[0])
			c.Stdout, c.Stderr = cmd.OutOrStdout(), cmd.ErrOrStderr()
			c.Env = append(os.Environ(), "CGO_ENABLED=1")
			if err := c.Run(); err != nil {
				return fmt.Errorf("go build failed: %w", err)
			}
			fmt.Fprintln(cmd.OutOrStdout(), "built "+output)
			return nil
		},
	}
	build.Flags().StringVarP(&output, "output", "o", "", "file to write (default <package name>.so)")
	cmd.AddCommand(build)
	return cmd
}
