package main

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/pelletier/go-toml/v2"
	"github.com/spf13/cobra"

	"github.com/snskArora/haulpass/internal/config"
)

func configCmd() *cobra.Command {
	cmd := &cobra.Command{Use: "config", Short: "Create, change and inspect profiles"}

	cmd.AddCommand(&cobra.Command{
		Use: "path", Short: "Print where the config file is", Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			p, err := configPath(cmd)
			if err == nil {
				fmt.Fprintln(cmd.OutOrStdout(), p)
			}
			return err
		},
	})

	cmd.AddCommand(&cobra.Command{
		Use: "example", Short: "Print a commented template for the config file", Args: cobra.NoArgs,
		Run: func(cmd *cobra.Command, _ []string) { fmt.Fprint(cmd.OutOrStdout(), config.Example) },
	})

	cmd.AddCommand(&cobra.Command{
		Use: "list", Short: "List the profiles", Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			_, f, err := loadMain(cmd)
			if err != nil {
				return err
			}
			for _, name := range f.Profiles {
				mark, where, state := " ", "in the config file", "ok"
				if name == f.Default {
					mark = "*"
				}
				if p := f.Profile[name]; p.File != nil {
					where = *p.File
				}
				if _, err := f.Resolve(name); err != nil {
					state = "BROKEN: " + err.Error()
				}
				fmt.Fprintf(cmd.OutOrStdout(), "%s %-16s %-40s %s\n", mark, name, where, state)
			}
			return nil
		},
	})

	cmd.AddCommand(&cobra.Command{
		Use: "show <name>", Short: "Print a profile's effective settings", Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			_, f, err := loadMain(cmd)
			if err != nil {
				return err
			}
			s, err := f.Resolve(args[0])
			if err != nil {
				return err
			}
			b, err := toml.Marshal(s)
			if err == nil {
				fmt.Fprint(cmd.OutOrStdout(), string(b))
			}
			return err
		},
	})

	cmd.AddCommand(&cobra.Command{
		Use: "use <name>", Short: "Make a profile the default", Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			path, err := configPath(cmd)
			if err != nil {
				return err
			}
			_, err = config.SetDefault(path, args[0])
			return err
		},
	})

	var file string
	var inline, makeDefault bool
	create := &cobra.Command{
		Use:   "create <name>",
		Short: "Create a profile by answering questions",
		Long: `Create a profile by answering questions.

By default the profile is written to its own file, which the config file then refers to. --file chooses where
that file goes (an absolute path); if it already exists it is checked and referenced as it is, with no questions.
--inline writes the profile into the config file itself, which rewrites that file and loses its comments.`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			name := args[0]
			if err := config.ValidName(name); err != nil {
				return err
			}
			path, err := configPath(cmd)
			if err != nil {
				return err
			}
			f, err := config.Load(path)
			if err != nil && !errors.Is(err, fs.ErrNotExist) {
				return err
			}
			var base config.Settings
			if f != nil {
				if _, taken := f.Profile[name]; taken {
					return fmt.Errorf("profile %q exists; use \"haulpass config update %s\"", name, name)
				}
				base = f.Base
			}
			if inline && file != "" {
				return errors.New("--inline and --file exclude each other")
			}
			if file != "" && !filepath.IsAbs(file) {
				return fmt.Errorf("--file %q must be an absolute path", file)
			}
			reuse := false
			if file != "" {
				if _, err := os.Stat(file); err == nil {
					reuse = true
					found, err := config.LoadStandalone(file)
					if err != nil {
						return fmt.Errorf("not referenced: %w", err)
					}
					merged := base
					config.Merge(&merged, found)
					if err := merged.Validate(); err != nil {
						return fmt.Errorf("not referenced, %s is not a usable profile: %w", file, err)
					}
				}
			}
			if !reuse {
				s, err := wizard(cmd, base, config.Settings{})
				if err != nil {
					return err
				}
				if inline {
					if _, err := config.SetInline(path, name, s); err != nil {
						return err
					}
				} else {
					if file == "" {
						file = filepath.Join(filepath.Dir(path), "profiles", name+".toml")
						if abs, err := filepath.Abs(file); err == nil {
							file = abs
						}
					}
					if err := config.WriteStandalone(file, s); err != nil {
						return err
					}
				}
			}
			if !inline {
				if _, err := config.AddReference(path, name, file); err != nil {
					if !reuse {
						os.Remove(file)
					}
					return err
				}
			}
			if makeDefault {
				if _, err := config.SetDefault(path, name); err != nil {
					return err
				}
			}
			f, err = config.Load(path)
			if err != nil {
				return err
			}
			if _, err := f.Resolve(name); err != nil {
				return fmt.Errorf("the profile was saved but is not usable yet: %w", err)
			}
			fmt.Fprintf(cmd.ErrOrStderr(), "profile %q saved\n", name)
			return nil
		},
	}
	create.Flags().StringVar(&file, "file", "", "absolute path of the profile's own file")
	create.Flags().BoolVar(&inline, "inline", false, "write the profile into the config file itself")
	create.Flags().BoolVar(&makeDefault, "default", false, "make it the default profile")
	cmd.AddCommand(create)

	cmd.AddCommand(&cobra.Command{
		Use: "update <name>", Short: "Change a profile by answering questions", Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			name := args[0]
			path, f, err := loadMain(cmd)
			if err != nil {
				return err
			}
			p, ok := f.Profile[name]
			if !ok {
				return fmt.Errorf("no profile %q", name)
			}
			if p.File != nil {
				cur, err := config.LoadStandalone(*p.File)
				if err != nil {
					return err
				}
				base := f.Base
				inlineOnly := p
				inlineOnly.File = nil
				config.Merge(&base, inlineOnly)
				s, err := wizard(cmd, base, cur)
				if err != nil {
					return err
				}
				if err := config.WriteStandalone(*p.File, s); err != nil {
					return err
				}
			} else {
				s, err := wizard(cmd, f.Base, p)
				if err != nil {
					return err
				}
				if _, err := config.SetInline(path, name, s); err != nil {
					return err
				}
			}
			fmt.Fprintf(cmd.ErrOrStderr(), "profile %q saved\n", name)
			return nil
		},
	})
	return cmd
}

func loadMain(cmd *cobra.Command) (string, *config.File, error) {
	path, err := configPath(cmd)
	if err != nil {
		return "", nil, err
	}
	f, err := config.Load(path)
	if errors.Is(err, fs.ErrNotExist) {
		return path, nil, fmt.Errorf("no config at %s; create a profile with \"haulpass config create <name>\"", path)
	}
	return path, f, err
}

// wizard asks for every setting. Enter keeps what is shown, "-" unsets. Nothing is written by the wizard itself:
// it returns the settings only when, layered over inherited, they are valid.
func wizard(cmd *cobra.Command, inherited, current config.Settings) (config.Settings, error) {
	in := bufio.NewReader(cmd.InOrStdin())
	out := cmd.ErrOrStderr()
	fmt.Fprintln(out, `Enter keeps the value shown, "-" unsets it.`)
	s := current
	for _, f := range config.Fields() {
		for {
			shown := "unset"
			if v, ok := f.Get(s); ok {
				shown = v
			} else if v, ok := f.Get(inherited); ok {
				shown = "inherited: " + v
			}
			fmt.Fprintf(out, "%s [%s]: ", f.Question, shown)
			line, err := in.ReadString('\n')
			if err != nil && (err != io.EOF || line == "") {
				return s, errors.New("input ended before every question was answered; nothing was written")
			}
			answer := strings.TrimSpace(line)
			if answer == "" {
				break
			}
			if answer == "-" {
				f.Clear(&s)
				break
			}
			if err := f.Set(&s, answer); err != nil {
				fmt.Fprintln(out, " ", err)
				continue
			}
			break
		}
	}
	merged := inherited
	config.Merge(&merged, s)
	merged.File = nil
	if err := merged.Validate(); err != nil {
		return s, fmt.Errorf("not saved: %w", err)
	}
	return s, nil
}
