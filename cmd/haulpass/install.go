package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"runtime"
	"strings"

	"github.com/spf13/cobra"

	"github.com/snskArora/haulpass/internal/config"
	"github.com/snskArora/haulpass/internal/transport"
)

type shell interface {
	Run(command string, stdin io.Reader) (string, error)
}

// installAgent puts binary at dest on the target. The new copy is checked there (same bytes, and it runs)
// before it takes the old one's place in a single rename, so a failed install leaves the target as it was.
func installAgent(sh shell, binary []byte, dest string, checkPlatform bool) (string, error) {
	if checkPlatform {
		got, err := sh.Run("uname -sm", nil)
		if err != nil {
			return "", fmt.Errorf("cannot tell what the target runs: %w", err)
		}
		if err := samePlatform(got); err != nil {
			return "", err
		}
	}
	sum := sha256.Sum256(binary)
	want := hex.EncodeToString(sum[:])
	q := shellQuote(dest)
	hash := func(file string) string {
		out, _ := sh.Run("sha256sum "+file+" 2>/dev/null || shasum -a 256 "+file+" 2>/dev/null || true", nil)
		first, _, _ := strings.Cut(strings.TrimSpace(out), " ")
		return first
	}
	old := hash(q)
	if old == want {
		return "already up to date", nil
	}
	tmp := shellQuote(dest + ".haulpass-new")
	if _, err := sh.Run("mkdir -p "+shellQuote(path.Dir(dest))+" && cat > "+tmp+" && chmod 755 "+tmp, bytes.NewReader(binary)); err != nil {
		return "", fmt.Errorf("upload: %w", err)
	}
	drop := func() { _, _ = sh.Run("rm -f "+tmp, nil) }
	if got := hash(tmp); got != want {
		drop()
		return "", fmt.Errorf("the copy on the target does not match (sha256 %q, want %s); nothing was replaced", got, want)
	}
	run := tmp
	if !strings.HasPrefix(dest, "/") {
		// without a slash in front a bare name would be looked up in PATH
		run = "./" + tmp
	}
	ver, err := sh.Run(run+" --version", nil)
	if err != nil {
		drop()
		return "", fmt.Errorf("the binary does not run on the target, nothing was replaced: %w", err)
	}
	if _, err := sh.Run("mv -f "+tmp+" "+q, nil); err != nil {
		drop()
		return "", fmt.Errorf("replace: %w", err)
	}
	what := "installed"
	if old != "" {
		what = "upgraded"
	}
	return what + ": " + strings.TrimSpace(ver), nil
}

func samePlatform(uname string) error {
	f := strings.Fields(uname)
	if len(f) != 2 {
		return fmt.Errorf("unexpected answer to uname: %q", strings.TrimSpace(uname))
	}
	goos := map[string]string{"Linux": "linux", "Darwin": "darwin"}[f[0]]
	arch := map[string]string{"x86_64": "amd64", "amd64": "amd64", "aarch64": "arm64", "arm64": "arm64"}[f[1]]
	if goos == runtime.GOOS && arch == runtime.GOARCH {
		return nil
	}
	return fmt.Errorf("the target runs %s %s and this binary is %s/%s: build one for the target (GOOS=... GOARCH=... go build) and pass it with --binary",
		f[0], f[1], runtime.GOOS, runtime.GOARCH)
}

type installTarget struct {
	to, agentPath, knownHosts string
	profile                   string
	settings                  config.Settings
}

func unitQuote(s string) string {
	return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`, "%", "%%", "$", "$$").Replace(s) + `"`
}

// timerUnits are a systemd user service and timer that run housekeeping for one profile's library. They need no root.
func timerUnits(name string, s config.Settings, agentPath string) (service, timer string) {
	exe := unitQuote(agentPath)
	if !strings.HasPrefix(agentPath, "/") {
		// %h is systemd's name for the user's home folder
		exe = `"%h/` + exe[1:]
	}
	args := []string{exe, "housekeeping", "--to", "local", "--root", unitQuote(*s.Root), "--hash", text(s.Hash, "sha256")}
	if l := text(s.Ledger, ""); l != "" {
		args = append(args, "--ledger", unitQuote(l))
	}
	if s.TrashDays != nil {
		args = append(args, "--trash-days", fmt.Sprint(*s.TrashDays))
	}
	if s.VerifyDays != nil {
		args = append(args, "--verify-days", fmt.Sprint(*s.VerifyDays))
	}
	service = "[Unit]\nDescription=haulpass housekeeping for " + name + "\n\n[Service]\nType=oneshot\nExecStart=" + strings.Join(args, " ") +
		"\nNice=10\nIOSchedulingClass=idle\nNoNewPrivileges=yes\n"
	timer = "[Unit]\nDescription=haulpass housekeeping timer for " + name + "\n\n[Timer]\nOnCalendar=" + text(s.Housekeeping, "daily") +
		"\nPersistent=true\nRandomizedDelaySec=30min\n\n[Install]\nWantedBy=timers.target\n"
	return service, timer
}

func installTimer(sh shell, name string, s config.Settings, agentPath string) (string, error) {
	if err := config.ValidName(name); err != nil {
		return "", err
	}
	service, timer := timerUnits(name, s, agentPath)
	unit := "haulpass-" + name
	dir := `"${XDG_CONFIG_HOME:-$HOME/.config}/systemd/user"`
	if _, err := sh.Run("mkdir -p "+dir+" && cat > "+dir+"/"+unit+".service", strings.NewReader(service)); err != nil {
		return "", fmt.Errorf("write the service: %w", err)
	}
	if _, err := sh.Run("cat > "+dir+"/"+unit+".timer", strings.NewReader(timer)); err != nil {
		return "", fmt.Errorf("write the timer: %w", err)
	}
	if _, err := sh.Run("systemctl --user daemon-reload && systemctl --user enable --now "+unit+".timer", nil); err != nil {
		return "", fmt.Errorf("the units are written but could not be enabled: %w", err)
	}
	status := "timer " + unit + ".timer enabled (" + text(s.Housekeeping, "daily") + ")"
	if linger, _ := sh.Run(`loginctl show-user "$(id -un)" -p Linger --value 2>/dev/null`, nil); strings.TrimSpace(linger) != "yes" {
		status += "; it only runs while that user is logged in until you run \"loginctl enable-linger\" on the target"
	}
	return status, nil
}

func installCmd() *cobra.Command {
	var (
		profiles, tos     []string
		binary, agentPath string
		knownHosts        string
		acceptNew, timer  bool
	)
	cmd := &cobra.Command{
		Use:     "install [--profile name]... [--to user@host]...",
		Aliases: []string{"upgrade"},
		Short:   "Put this haulpass on one or more targets, or replace the copy there",
		Long: `Put this haulpass on one or more targets, or replace the copy there.

Targets come from --profile and --to, both repeatable; with neither, the default profile is used. The binary is
copied over SSH, compared by sha256 and run once on the target before it replaces the old copy. A target that
already holds the same binary is left alone.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			var targets []installTarget
			for _, to := range tos {
				targets = append(targets, installTarget{to: to, agentPath: agentPath, knownHosts: knownHosts})
			}
			if len(profiles) > 0 || len(tos) == 0 {
				cfg, err := configPath(cmd)
				if err != nil {
					return err
				}
				f, err := config.Load(cfg)
				if err != nil {
					return fmt.Errorf("%w\ngive --to user@host, or create a profile first", err)
				}
				if len(profiles) == 0 {
					if f.Default == "" {
						return errors.New("the config names no default profile: give --profile or --to")
					}
					profiles = []string{f.Default}
				}
				for _, name := range profiles {
					s, err := f.Resolve(name)
					if err != nil {
						return err
					}
					if s.To == nil {
						return fmt.Errorf("profile %s names no target", name)
					}
					targets = append(targets, installTarget{to: *s.To, agentPath: text(s.AgentPath, agentPath), knownHosts: text(s.KnownHosts, ""), profile: name, settings: s})
				}
			}
			src := binary
			if src == "" {
				var err error
				if src, err = os.Executable(); err != nil {
					return err
				}
			}
			data, err := os.ReadFile(src)
			if err != nil {
				return err
			}
			out := cmd.OutOrStdout()
			failed := 0
			seen := map[string]bool{}
			for _, t := range targets {
				dest := strings.TrimPrefix(text(&t.agentPath, ".local/bin/haulpass"), "~/")
				if seen[t.to+" "+dest] {
					continue
				}
				seen[t.to+" "+dest] = true
				if t.to == "local" {
					fmt.Fprintf(out, "%s: nothing to install, the target is this machine\n", t.to)
					continue
				}
				status, err := installOne(cmd, t, dest, data, binary == "", acceptNew, timer)
				if err != nil {
					failed++
					status = "FAILED: " + err.Error()
				}
				fmt.Fprintf(out, "%s:%s  %s\n", t.to, dest, status)
			}
			if failed > 0 {
				return fmt.Errorf("%d of %d targets failed", failed, len(seen))
			}
			return nil
		},
	}
	f := cmd.Flags()
	f.StringArrayVar(&profiles, "profile", nil, "profile whose target gets the agent; repeat for more")
	f.StringArrayVar(&tos, "to", nil, "target as user@host[:port]; repeat for more")
	f.StringVar(&agentPath, "agent-path", "", "where the binary goes on a --to target (default .local/bin/haulpass)")
	f.StringVar(&knownHosts, "known-hosts", "", "known_hosts file for --to targets (default ~/.ssh/known_hosts)")
	f.StringVar(&binary, "binary", "", "install this file and not the running binary, for a target of another OS or CPU")
	f.BoolVar(&acceptNew, "accept-new-host-key", false, "record the key of a host not yet in known_hosts")
	f.BoolVar(&timer, "timer", false, "also install a systemd user timer that runs housekeeping for each --profile target")
	return cmd
}

func installOne(cmd *cobra.Command, t installTarget, dest string, data []byte, checkPlatform, acceptNew, timer bool) (string, error) {
	d, err := sshDialer(t.to, dest, t.knownHosts, acceptNew, askPassword(t.to))
	if err != nil {
		return "", err
	}
	sh, err := d.(*transport.SSH).Shell(cmd.Context())
	if err != nil {
		return "", err
	}
	defer sh.Close()
	status, err := installAgent(sh, data, dest, checkPlatform)
	if err != nil || !timer {
		return status, err
	}
	if t.profile == "" {
		return status + "; no timer: --timer needs a --profile, which names the root to keep", nil
	}
	if err := t.settings.Validate(); err != nil {
		return status, fmt.Errorf("no timer, profile %s is not usable: %w", t.profile, err)
	}
	ts, err := installTimer(sh, t.profile, t.settings, dest)
	if err != nil {
		return status, err
	}
	return status + "; " + ts, nil
}
