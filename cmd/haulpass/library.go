package main

import (
	"bufio"
	"bytes"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"golang.org/x/term"

	"github.com/snskArora/haulpass/internal/audit"
	"github.com/snskArora/haulpass/internal/config"
	"github.com/snskArora/haulpass/internal/hauler"
	"github.com/snskArora/haulpass/internal/transport"
)

func library(s config.Settings) audit.Library {
	return audit.Library{Root: *s.Root, Hash: text(s.Hash, "sha256"), Ledger: text(s.Ledger, ""), Docks: s.Scan.Docks, Embargos: s.Scan.Embargos}
}

// libraryArgs are the flags that make a haulpass on the target work on the same library, in place.
func libraryArgs(s config.Settings) []string {
	args := []string{"--to", "local", "--root", *s.Root, "--hash", text(s.Hash, "sha256")}
	if l := text(s.Ledger, ""); l != "" {
		args = append(args, "--ledger", l)
	}
	return args
}

func targetShell(cmd *cobra.Command, s config.Settings, acceptNew bool) (*transport.Shell, string, error) {
	agentPath := strings.TrimPrefix(text(s.AgentPath, ".local/bin/haulpass"), "~/")
	d, err := sshDialer(*s.To, agentPath, text(s.KnownHosts, ""), acceptNew, askPassword(*s.To))
	if err != nil {
		return nil, "", err
	}
	sh, err := d.(*transport.SSH).Shell(cmd.Context())
	return sh, agentPath, err
}

// lineWriter hands complete lines to fn as they arrive.
type lineWriter struct {
	buf bytes.Buffer
	fn  func([]byte)
}

func (w *lineWriter) Write(p []byte) (int, error) {
	w.buf.Write(p)
	for {
		i := bytes.IndexByte(w.buf.Bytes(), '\n')
		if i < 0 {
			return len(p), nil
		}
		line := append([]byte(nil), w.buf.Next(i + 1)[:i]...)
		w.fn(line)
	}
}

// onTarget runs this same command on the target against the library there and feeds its JSON events to emit.
func onTarget(cmd *cobra.Command, s config.Settings, acceptNew bool, args []string, stdin io.Reader, emit func(audit.Event)) error {
	sh, agentPath, err := targetShell(cmd, s, acceptNew)
	if err != nil {
		return err
	}
	defer sh.Close()
	line := shellQuote(agentPath)
	for _, a := range args {
		line += " " + shellQuote(a)
	}
	sawSummary := false
	err = sh.RunTo(line, stdin, &lineWriter{fn: func(b []byte) {
		var e audit.Event
		if json.Unmarshal(b, &e) == nil && e.Kind != "" {
			sawSummary = sawSummary || e.Kind == audit.Summary
			emit(e)
		}
	}})
	if err != nil && sawSummary {
		// the remote side exits non-zero when it found problems; the events already said so
		return nil
	}
	return explain(err, agentPath)
}

// reporter prints audit events for a person, or passes them on as JSON lines, and counts the problems.
type reporter struct {
	out, errOut io.Writer
	asJSON      bool
	live        bool
	verb        string
	bad         int
	summary     audit.Event
}

func newReporter(cmd *cobra.Command, asJSON bool, verb string) *reporter {
	r := &reporter{out: cmd.OutOrStdout(), errOut: cmd.ErrOrStderr(), asJSON: asJSON, verb: verb}
	if f, ok := fileOf(r.errOut); ok {
		r.live = term.IsTerminal(int(f.Fd()))
	}
	return r
}

func (r *reporter) emit(e audit.Event) {
	if e.Problem() {
		r.bad++
	}
	if e.Kind == audit.Summary {
		r.summary = e
	}
	if r.asJSON {
		_ = json.NewEncoder(r.out).Encode(e)
		return
	}
	switch e.Kind {
	case audit.Progress:
		if r.live {
			rate := ""
			if e.Rate > 0 {
				rate = "  " + human(e.Rate) + "/s"
			}
			fmt.Fprintf(r.errOut, "\r\033[K%s  %d/%d files  %s%s  %s", r.verb, e.Done, e.Total, human(e.Bytes), rate, e.Path)
		}
	case audit.Summary, audit.Known:
	default:
		if r.live {
			fmt.Fprint(r.errOut, "\r\033[K")
		}
		line := e.Kind
		if e.Path != "" {
			line += "  " + e.Path
		}
		if e.Message != "" {
			line += "  " + e.Message
		}
		fmt.Fprintln(r.out, line)
	}
}

func (r *reporter) done() {
	if r.live && !r.asJSON {
		fmt.Fprint(r.errOut, "\r\033[K")
	}
}

func customsCmd() *cobra.Command {
	var (
		profile, sub            string
		scan, asJSON, acceptNew bool
		jobs                    int
	)
	cmd := &cobra.Command{
		Use:     "customs [--profile name | --to user@host --root /path] [--scan] [--path folder]",
		Aliases: []string{"verify"},
		Short:   "Check every file on the target against the ledger; with --scan also list files the ledger does not know",
		Long: `Check every file on the target against the ledger. The check runs on the target: each file is read back from
the disk and hashed there, several files at a time (--jobs), and only the findings travel. Nothing is changed.

  missing     the ledger lists it, the disk does not have it
  mismatch    the content is no longer what was stamped
  unreadable  it could not be read
  untracked   (with --scan) on the disk, not in the ledger; "haulpass import" can adopt it after proof

The profile's [scan] section narrows the walk for untracked files: "docks" are the only folders walked (empty:
the whole root) and "embargos" are files and folders left out (empty: none). --path overrides the docks; the
embargos still apply. The ledger check itself always covers every stamped file (or those below --path).`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			s, err := settings(cmd, profile)
			if err != nil {
				return err
			}
			rep := newReporter(cmd, asJSON, "customs")
			start := time.Now()
			if *s.To == "local" {
				lib := library(s)
				lib.Jobs = jobs
				_, err = lib.Verify(sub, scan, rep.emit)
			} else {
				args := append([]string{"customs"}, libraryArgs(s)...)
				args = append(args, "--json", "--jobs", strconv.Itoa(jobs))
				if scan {
					args = append(args, "--scan")
					if len(s.Scan.Docks) > 0 {
						args = append(args, "--scan-docks", config.JoinList(s.Scan.Docks))
					}
					if len(s.Scan.Embargos) > 0 {
						args = append(args, "--scan-embargos", config.JoinList(s.Scan.Embargos))
					}
				}
				if sub != "" {
					args = append(args, "--path", sub)
				}
				err = onTarget(cmd, s, acceptNew, args, nil, rep.emit)
			}
			rep.done()
			if err != nil {
				return err
			}
			if !asJSON {
				took := time.Since(start)
				speed := ""
				if took > time.Second {
					speed = fmt.Sprintf(" (%s/s)", human(uint64(float64(rep.summary.Bytes)/took.Seconds())))
				}
				fmt.Fprintf(rep.errOut, "%d files checked, %s, %d problems, in %s%s\n", rep.summary.Done, human(rep.summary.Bytes), rep.bad, took.Round(time.Millisecond), speed)
			}
			if rep.bad > 0 {
				if !asJSON {
					fmt.Fprintln(rep.errOut, "missing or mismatch: \"haulpass haul --repair -d <folder> -s <originals>\" replaces them; untracked: \"haulpass import\" adopts them")
				}
				return fmt.Errorf("%d problems found", rep.bad)
			}
			return nil
		},
	}
	f := cmd.Flags()
	f.StringVar(&profile, "profile", "", "profile to use")
	settingFlags(cmd)
	f.BoolVar(&scan, "scan", false, "also walk the library for files the ledger does not know")
	f.StringVar(&sub, "path", "", "check only this folder below the root")
	f.IntVar(&jobs, "jobs", 0, "files read at the same time on the target (0: one per processor there, 16 at most)")
	f.BoolVar(&asJSON, "json", false, "print events as JSON lines")
	f.BoolVar(&acceptNew, "accept-new-host-key", false, "record the key of a host not yet in known_hosts")
	return cmd
}

func importCmd() *cobra.Command {
	var (
		profile           string
		sources           []string
		asJSON, acceptNew bool
	)
	cmd := &cobra.Command{
		Use:   "import [--profile name | --to user@host --root /path] -d <folder below root> -s <original> [-s ...]",
		Short: "Stamp files that reached the target another way, after proving each equals its original here",
		Long: `Stamp files that reached the target another way (a USB disk, a plain copy) into the ledger.

Give the originals with --src and the folder they sit in on the target with --dest, as for "haul". Each original
is hashed here; the copy on the target is read back and hashed there; only an equal copy is stamped. Nothing is
sent, moved or changed. A file with no original to prove it against cannot be imported: haul it again.`,
		RunE: func(cmd *cobra.Command, args []string) error {
			args = append(sources, args...)
			if len(args) == 0 {
				return errors.New("nothing to import: give at least one --src (-s) holding the originals")
			}
			s, err := settings(cmd, profile)
			if err != nil {
				return err
			}
			rep := newReporter(cmd, asJSON, "proving")
			n := 0
			originals, err := hauler.Manifest(cmd.Context(), args, text(s.Dest, ""), text(s.Hash, "sha256"), func(o hauler.Original) {
				n++
				if rep.live && !asJSON {
					fmt.Fprintf(rep.errOut, "\r\033[Khashing originals  %d  %s", n, o.Rel)
				}
			})
			rep.done()
			if err != nil {
				return err
			}
			claims := make([]audit.Claim, len(originals))
			for i, o := range originals {
				claims[i] = audit.Claim{Path: o.Rel, Size: o.Size, Hash: hex.EncodeToString(o.Sum)}
			}
			if *s.To == "local" {
				_, err = library(s).Adopt(claims, rep.emit)
			} else {
				var in bytes.Buffer
				enc := json.NewEncoder(&in)
				for _, c := range claims {
					_ = enc.Encode(c)
				}
				err = onTarget(cmd, s, acceptNew, append([]string{"agent", "adopt"}, libraryArgs(s)[2:]...), &in, rep.emit)
			}
			rep.done()
			if err != nil {
				return err
			}
			if !asJSON {
				fmt.Fprintf(rep.errOut, "%d of %d stamped, %d refused\n", rep.summary.Done, len(claims), rep.bad)
			}
			if rep.bad > 0 {
				return fmt.Errorf("%d files were not imported", rep.bad)
			}
			return nil
		},
	}
	f := cmd.Flags()
	f.StringVar(&profile, "profile", "", "profile to use")
	settingFlags(cmd)
	f.StringArrayVarP(&sources, "src", "s", nil, "original file or folder; repeat for more")
	f.BoolVar(&asJSON, "json", false, "print events as JSON lines")
	f.BoolVar(&acceptNew, "accept-new-host-key", false, "record the key of a host not yet in known_hosts")
	return cmd
}

// adoptCmd is the target's half of import: claims arrive on stdin, events leave on stdout.
func adoptCmd() *cobra.Command {
	var root, hash, ledgerName string
	cmd := &cobra.Command{
		Use: "adopt", Hidden: true, Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			var claims []audit.Claim
			sc := bufio.NewScanner(cmd.InOrStdin())
			sc.Buffer(make([]byte, 1<<20), 1<<20)
			for sc.Scan() {
				var c audit.Claim
				if err := json.Unmarshal(sc.Bytes(), &c); err != nil {
					return err
				}
				claims = append(claims, c)
			}
			enc := json.NewEncoder(cmd.OutOrStdout())
			bad, err := audit.Library{Root: root, Hash: hash, Ledger: ledgerName}.Adopt(claims, func(e audit.Event) { _ = enc.Encode(e) })
			if err == nil && bad > 0 {
				err = fmt.Errorf("%d refused", bad)
			}
			return err
		},
	}
	cmd.Flags().StringVar(&root, "root", "", "")
	cmd.Flags().StringVar(&hash, "hash", "sha256", "")
	cmd.Flags().StringVar(&ledgerName, "ledger", "", "")
	return cmd
}

func days(p *float64, fallback float64) time.Duration {
	d := fallback
	if p != nil {
		d = *p
	}
	return time.Duration(d * 24 * float64(time.Hour))
}

func housekeepingCmd() *cobra.Command {
	var (
		profile           string
		partDays          float64
		asJSON, acceptNew bool
	)
	cmd := &cobra.Command{
		Use:   "housekeeping [--profile name | --to user@host --root /path]",
		Short: "Purge the trash, remove part files nobody resumed, and verify when a check is due",
		Long: `Purge the trash, remove part files nobody resumed, and verify when a check is due.

  trash   files replaced more than trash_days ago are deleted (default 5)
  parts   part files untouched for --part-days are deleted (default 7)
  verify  runs when verify_days is set and the last whole-library check is older than that

It does nothing while a transfer holds the root. "haulpass agent install --timer" makes the target run it on a schedule.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			s, err := settings(cmd, profile)
			if err != nil {
				return err
			}
			rep := newReporter(cmd, asJSON, "customs")
			if *s.To != "local" {
				args := append([]string{"housekeeping"}, libraryArgs(s)...)
				args = append(args, "--json", "--part-days", strconv.FormatFloat(partDays, 'f', -1, 64))
				for key, v := range map[string]*float64{"--trash-days": s.TrashDays, "--verify-days": s.VerifyDays} {
					if v != nil {
						args = append(args, key, strconv.FormatFloat(*v, 'f', -1, 64))
					}
				}
				err = onTarget(cmd, s, acceptNew, args, nil, rep.emit)
				rep.done()
				if err == nil && rep.bad > 0 {
					err = fmt.Errorf("%d problems found", rep.bad)
				}
				return err
			}
			lib := library(s)
			note := func(msg string) { rep.emit(audit.Event{Kind: "note", Message: msg}) }
			parts, busy, err := lib.Tidy(audit.Keep{Trash: days(s.TrashDays, 5), Parts: days(&partDays, 7)}, time.Now())
			switch {
			case err != nil:
				return err
			case busy:
				note("a transfer holds the root: nothing was tidied this time")
			default:
				note(fmt.Sprintf("trash purged, %d stale part files removed", parts))
			}
			every := days(s.VerifyDays, 0)
			last, _, known := lib.LastVerify()
			switch {
			case every <= 0:
				note("scheduled verify is off (verify_days is not set)")
			case known && time.Since(last) < every:
				note("verify not due: last one finished " + last.Format("2006-01-02 15:04"))
			default:
				bad, err := lib.Verify("", false, rep.emit)
				rep.done()
				if err != nil {
					return err
				}
				note(fmt.Sprintf("verify finished: %d files, %d problems", rep.summary.Done, bad))
				if bad > 0 {
					return fmt.Errorf("%d problems found", bad)
				}
			}
			return nil
		},
	}
	f := cmd.Flags()
	f.StringVar(&profile, "profile", "", "profile to use")
	settingFlags(cmd)
	f.Float64Var(&partDays, "part-days", 7, "delete part files untouched for this many days (0 keeps them)")
	f.BoolVar(&asJSON, "json", false, "print events as JSON lines")
	f.BoolVar(&acceptNew, "accept-new-host-key", false, "record the key of a host not yet in known_hosts")
	return cmd
}
