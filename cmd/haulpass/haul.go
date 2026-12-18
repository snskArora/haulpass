package main

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"os"
	"os/signal"
	"os/user"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/spf13/cobra"
	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/knownhosts"
	"golang.org/x/term"

	"github.com/snskArora/haulpass/internal/agent"
	"github.com/snskArora/haulpass/internal/config"
	"github.com/snskArora/haulpass/internal/hauler"
	"github.com/snskArora/haulpass/internal/transport"
	"github.com/snskArora/haulpass/internal/wire"
	"github.com/snskArora/haulpass/plugin"
)

func flagName(key string) string { return strings.NewReplacer("_", "-", ".", "-").Replace(key) }

func configPath(cmd *cobra.Command) (string, error) {
	if p, _ := cmd.Flags().GetString("config"); p != "" {
		return p, nil
	}
	return config.DefaultPath()
}

func haulCmd() *cobra.Command {
	var (
		profile                              string
		sources                              []string
		asJSON, dryRun, acceptNew, overwrite bool
		repair                               bool
	)
	cmd := &cobra.Command{
		Use:     "haul [--profile name | --to user@host --root /path] -d <folder below root> -s <file or folder> [-s ...]",
		Aliases: []string{"send"},
		Short:   "Haul files to the target, pass them through customs there, then stamp them into the ledger",
		Long: `Haul files to the target, pass them through customs there, then stamp them into the ledger.

Every --src is copied into the --dest folder, which is a path below --root on the target. A file lands in --dest
under its own name. A folder is copied recursively and its contents land in --dest, not the folder itself: to
keep the folder's name, end --dest with it. Two sources that would land on the same path are refused.

Settings come from a profile: the one named by --profile, or the default profile when --to is not given.
Any setting flag overrides the profile for this run only.`,
		RunE: func(cmd *cobra.Command, args []string) error {
			args = append(sources, args...)
			if len(args) == 0 {
				return errors.New("nothing to haul: give at least one --src (-s)")
			}
			s, err := settings(cmd, profile)
			if err != nil {
				return err
			}
			opt, err := options(s)
			if err != nil {
				return err
			}
			opt.Overwrite, opt.DryRun, opt.Repair = overwrite, dryRun, repair
			var plugins pluginSet
			if !dryRun {
				if plugins, err = loadPlugins(s, terminalAsker); err != nil {
					return err
				}
				defer plugins.close()
			}

			var dialer transport.Dialer
			if *s.To == "local" {
				dialer = agent.Local{Options: agent.Options{Version: version}}
			} else if dialer, err = sshDialer(*s.To, text(s.AgentPath, ".local/bin/haulpass"), text(s.KnownHosts, ""), acceptNew, askPassword(*s.To)); err != nil {
				return err
			}
			ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt)
			defer stop()
			start := time.Now()
			out, errOut := cmd.OutOrStdout(), cmd.ErrOrStderr()
			show := printer(asJSON, dryRun, out, errOut)
			var stamped []string
			res, err := hauler.Haul(ctx, dialer, opt, args, func(e hauler.Event) {
				if e.Kind == hauler.Stamped {
					stamped = append(stamped, e.Path)
				}
				show(e)
			})
			err = explain(err, text(s.AgentPath, ".local/bin/haulpass"))
			took := time.Since(start).Round(time.Millisecond)
			switch {
			case res == nil:
			case asJSON:
				_ = json.NewEncoder(out).Encode(map[string]any{"kind": "summary", "stamped": res.Sent, "skipped": res.Skipped,
					"failed": len(res.Failed), "bytes": res.Bytes, "sent_bytes": res.Raw, "wire_bytes": res.Wire, "level": res.Level, "seconds": took.Seconds(), "dry_run": dryRun})
			case dryRun:
				fmt.Fprintf(errOut, "dry run: %d already on the target, nothing sent\n", res.Skipped)
			default:
				if f, ok := fileOf(errOut); ok && term.IsTerminal(int(f.Fd())) {
					fmt.Fprint(errOut, "\r\033[K")
				}
				fmt.Fprintf(errOut, "%d stamped, %d skipped, %d failed, %s in %s%s\n",
					res.Sent, res.Skipped, len(res.Failed), human(res.Bytes), took, over(res.Streams))
				if res.Raw > 0 {
					fmt.Fprintf(errOut, "compression: %s sent as %s (%.1f%% saved), effort at the end: %s\n",
						human(res.Raw), human(res.Wire), 100*(1-float64(res.Wire)/float64(res.Raw)), res.Level)
				}
			}
			if res != nil && !dryRun {
				name := profile
				if name == "" && !cmd.Flags().Changed("to") {
					if path, perr := configPath(cmd); perr == nil {
						if f, lerr := config.Load(path); lerr == nil {
							name = f.Default
						}
					}
				}
				// the haul is over: Ctrl-C from here on gives up on the plugins
				stop()
				after, done := signal.NotifyContext(cmd.Context(), os.Interrupt)
				defer done()
				for _, line := range plugins.afterHaul(after, plugin.Report{Profile: name, Target: *s.To, Root: *s.Root, Dest: opt.Dest,
					Stamped: stamped, Skipped: res.Skipped, Failed: len(res.Failed), Bytes: res.Bytes}) {
					if asJSON {
						_ = json.NewEncoder(out).Encode(map[string]any{"kind": "plugin", "message": line})
					} else {
						fmt.Fprintln(errOut, line)
					}
				}
			}
			return err
		},
	}
	f := cmd.Flags()
	f.StringVar(&profile, "profile", "", "profile to use")
	settingFlags(cmd)
	f.StringArrayVarP(&sources, "src", "s", nil, "file or folder to haul; repeat for more")
	f.BoolVar(&overwrite, "overwrite", false, "let this one transfer replace files whose content differs")
	f.BoolVar(&repair, "repair", false, "have the target read back files it already has; replace any that no longer match the original")
	f.BoolVar(&acceptNew, "accept-new-host-key", false, "record the key of a host not yet in known_hosts")
	f.BoolVar(&dryRun, "dry-run", false, "plan and check, send nothing")
	f.BoolVar(&asJSON, "json", false, "print events as JSON lines")
	return cmd
}

// settingFlags gives a command one flag per config key.
func settingFlags(cmd *cobra.Command) {
	f := cmd.Flags()
	for _, field := range config.Fields() {
		if field.Key == "dest" {
			f.StringP("dest", "d", "", "folder below the root that the sources are copied into")
			continue
		}
		f.String(flagName(field.Key), "", field.Question)
	}
}

// settings layers the flags given on the command line over the chosen profile.
func settings(cmd *cobra.Command, profile string) (config.Settings, error) {
	var s config.Settings
	if profile != "" || !cmd.Flags().Changed("to") {
		path, err := configPath(cmd)
		if err != nil {
			return s, err
		}
		f, err := config.Load(path)
		switch {
		case errors.Is(err, fs.ErrNotExist) && profile == "":
			return s, fmt.Errorf("no config at %s: give --to and --root, or create a profile with \"haulpass config create <name>\"", path)
		case err != nil:
			return s, err
		}
		if profile == "" {
			profile = f.Default
		}
		if profile == "" {
			return s, fmt.Errorf("%s names no default profile: give --profile", path)
		}
		if s, err = f.Resolve(profile); err != nil {
			return s, err
		}
	}
	for _, field := range config.Fields() {
		if name := flagName(field.Key); cmd.Flags().Changed(name) {
			v, _ := cmd.Flags().GetString(name)
			if err := field.Set(&s, v); err != nil {
				return s, fmt.Errorf("--%s: %w", name, err)
			}
		}
	}
	return s, s.Validate()
}

func text(p *string, fallback string) string {
	if p == nil || *p == "" {
		return fallback
	}
	return *p
}

func number(p *int) int {
	if p == nil {
		return 0
	}
	return *p
}

func size(p *string) uint64 {
	if p == nil {
		return 0
	}
	n, _ := config.ParseSize(*p)
	return n
}

// options turns validated settings into hauler options; whatever is unset keeps the hauler's default.
func options(s config.Settings) (hauler.Options, error) {
	opt := hauler.Options{
		Version:      version,
		Root:         text(s.Root, ""),
		Dest:         text(s.Dest, ""),
		Hash:         text(s.Hash, ""),
		Ledger:       text(s.Ledger, ""),
		Streams:      number(s.Streams),
		ChunkSize:    int(size(s.ChunkSize)),
		MemoryCap:    int64(size(s.Memory)),
		MinFree:      size(s.MinFree),
		RequirePaths: s.RequirePaths,
		SkipCompress: s.NoCompress,
		Limit:        size(s.Limit),
		SameMachine:  s.To != nil && *s.To == "local",
		Compression:  text(s.Compression, ""),
		Level:        number(s.Level),
		LevelMin:     number(s.LevelMin),
		LevelMax:     number(s.LevelMax),
		BatchBelow:   int(size(s.BatchBelow)),
		TestAbove:    int64(size(s.CompressAbove)),
	}
	// in the config a zero is a choice, not "unset": no batching, and every file tested for compression
	if s.BatchBelow != nil && opt.BatchBelow == 0 {
		opt.BatchBelow = -1
	}
	if s.CompressAbove != nil && opt.TestAbove == 0 {
		opt.TestAbove = 1
	}
	if len(opt.SkipCompress) == 1 && opt.SkipCompress[0] == "none" {
		opt.SkipCompress = []string{}
	}
	if s.TrashDays != nil {
		if *s.TrashDays == 0 {
			opt.Trash = -1
		} else {
			opt.Trash = time.Duration(*s.TrashDays * 24 * float64(time.Hour))
		}
	}
	return opt, nil
}

func sshDialer(target, agentPath, knownHosts string, acceptNew bool, prompt func() (string, error)) (transport.Dialer, error) {
	userName, host, ok := strings.Cut(target, "@")
	if !ok {
		host = userName
		u, err := user.Current()
		if err != nil {
			return nil, err
		}
		userName = u.Username
	}
	if _, _, err := net.SplitHostPort(host); err != nil {
		host = net.JoinHostPort(host, "22")
	}
	if knownHosts == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return nil, err
		}
		knownHosts = filepath.Join(home, ".ssh", "known_hosts")
	}
	check, err := knownhosts.New(knownHosts)
	if err != nil {
		return nil, fmt.Errorf("known_hosts: %w", err)
	}
	algos := knownAlgorithms(check, host)
	var acceptedMu sync.Mutex
	var accepted []byte
	hostKey := func(hostname string, remote net.Addr, key ssh.PublicKey) error {
		err := check(hostname, remote, key)
		var ke *knownhosts.KeyError
		if err == nil || !errors.As(err, &ke) {
			return err
		}
		if len(ke.Want) > 0 {
			return fmt.Errorf("host %s presented a %s key (%s) that differs from the one in %s; if the host was reinstalled, remove its old line with \"ssh-keygen -R\"",
				hostname, key.Type(), ssh.FingerprintSHA256(key), knownHosts)
		}
		acceptedMu.Lock()
		defer acceptedMu.Unlock()
		if accepted != nil {
			if bytes.Equal(accepted, key.Marshal()) {
				return nil
			}
			return fmt.Errorf("host %s presented a different key than a moment ago", hostname)
		}
		fp := ssh.FingerprintSHA256(key)
		if !acceptNew {
			return fmt.Errorf("host %s is not in %s (key %s); connect once with ssh, or pass --accept-new-host-key", hostname, knownHosts, fp)
		}
		f, err := os.OpenFile(knownHosts, os.O_APPEND|os.O_WRONLY, 0o600)
		if err != nil {
			return err
		}
		defer f.Close()
		if _, err = fmt.Fprintln(f, knownhosts.Line([]string{knownhosts.Normalize(hostname)}, key)); err != nil {
			return err
		}
		accepted = key.Marshal()
		return nil
	}
	return &transport.SSH{
		Addr:              host,
		User:              userName,
		Auth:              transport.PasswordAuth(prompt),
		HostKey:           hostKey,
		HostKeyAlgorithms: algos,
		Command:           shellQuote(agentPath) + " agent",
		Timeout:           20 * time.Second,
	}, nil
}

// knownAlgorithms lists the key types known_hosts holds for the host, so the server is asked for a key
// that can be checked. Without it the server may offer another of its keys and look like a mismatch.
func knownAlgorithms(check ssh.HostKeyCallback, addr string) []string {
	pub, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return nil
	}
	probe, err := ssh.NewPublicKey(pub)
	if err != nil {
		return nil
	}
	var ke *knownhosts.KeyError
	if !errors.As(check(addr, &net.TCPAddr{}, probe), &ke) {
		return nil
	}
	var out []string
	seen := map[string]bool{}
	for _, k := range ke.Want {
		t := k.Key.Type()
		if seen[t] {
			continue
		}
		seen[t] = true
		if t == ssh.KeyAlgoRSA {
			out = append(out, ssh.KeyAlgoRSASHA512, ssh.KeyAlgoRSASHA256)
		}
		out = append(out, t)
	}
	return out
}

// readPassword asks at the terminal; tests replace it.
var readPassword = func(target string) (string, error) {
	fmt.Fprintf(os.Stderr, "%s password: ", target)
	b, err := term.ReadPassword(int(os.Stdin.Fd()))
	fmt.Fprintln(os.Stderr)
	return string(b), err
}

func askPassword(target string) func() (string, error) {
	return func() (string, error) { return readPassword(target) }
}

// explain adds what to do about the two failures a first run against a new target usually hits.
func explain(err error, agentPath string) error {
	if err == nil {
		return nil
	}
	msg := err.Error()
	switch {
	case errors.Is(err, wire.ErrNotHaulpass):
		return fmt.Errorf("%w\nA login script on the target that prints text for non-interactive logins is the usual cause; \"ssh user@host true\" must print nothing", err)
	case strings.Contains(msg, "the agent on the target exited") && (strings.Contains(msg, "not found") || strings.Contains(msg, "No such file")):
		return fmt.Errorf("%w\nhaulpass is not installed on the target at %s; copy the Linux binary there, or point --agent-path at it", err, agentPath)
	}
	return err
}

func over(streams int) string {
	switch {
	case streams < 1:
		return ""
	case streams == 1:
		return " over 1 stream"
	}
	return fmt.Sprintf(" over %d streams", streams)
}

func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

func printer(asJSON, dryRun bool, out, errOut io.Writer) func(hauler.Event) {
	if asJSON {
		enc := json.NewEncoder(out)
		return func(e hauler.Event) { _ = enc.Encode(e) }
	}
	live, fd := false, 0
	if f, ok := fileOf(errOut); ok {
		fd = int(f.Fd())
		live = term.IsTerminal(fd)
	}
	bar := newProgress(errOut, func() int { w, _, _ := term.GetSize(fd); return w })
	return func(e hauler.Event) {
		switch e.Kind {
		case hauler.Planned:
			bar.planned(e)
			if dryRun {
				fmt.Fprintf(errOut, "would haul  %s  %s\n", e.Path, human(e.Total))
			}
			return
		case hauler.Started:
			return
		case hauler.Comparing:
			// while files travel the bar has the line; before that the comparison is all there is to show
			if live && bar.files == 0 {
				fmt.Fprint(errOut, "\r\033[K")
				if e.Message != "" {
					fmt.Fprintf(errOut, "comparing with the target  %s", e.Message)
				}
			}
			return
		}
		bar.update(e)
		if e.Kind != hauler.Hauling && e.Kind != hauler.Customs {
			if live {
				bar.clear()
			}
			line := string(e.Kind)
			if e.Path != "" {
				line += "  " + e.Path
			}
			if e.Message != "" {
				line += "  " + e.Message
			}
			fmt.Fprintln(errOut, line)
		}
		if live && !dryRun {
			bar.draw(e.Kind != hauler.Hauling && e.Kind != hauler.Customs)
		}
	}
}

var units = []struct {
	suffix string
	mult   uint64
}{{"TiB", 1 << 40}, {"GiB", 1 << 30}, {"MiB", 1 << 20}, {"KiB", 1 << 10}}

func human(n uint64) string {
	for _, u := range units {
		if n >= u.mult {
			return fmt.Sprintf("%.1f %s", float64(n)/float64(u.mult), u.suffix)
		}
	}
	return fmt.Sprintf("%d B", n)
}
