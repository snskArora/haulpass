package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/spf13/cobra"

	"github.com/snskArora/haulpass/internal/agent"
	"github.com/snskArora/haulpass/internal/audit"
	"github.com/snskArora/haulpass/internal/config"
	"github.com/snskArora/haulpass/internal/hashes"
	"github.com/snskArora/haulpass/internal/ledger"
)

func ledgerCmd() *cobra.Command {
	cmd := &cobra.Command{Use: "ledger", Short: "Work on the ledger itself"}
	cmd.AddCommand(migrateCmd())
	return cmd
}

func migrateCmd() *cobra.Command {
	var (
		profile, to, job        string
		jobs                    int
		asJSON, acceptNew, stop bool
	)
	cmd := &cobra.Command{
		Use:   "migrate [--profile name | --to user@host --root /path] --new-hash <sha256|xxh3-128|blake3>",
		Short: "Move the ledger to another hash, checking every file against its old hash first",
		Long: `Move the ledger to another hash. It runs on the target and reads every stamped file once, hashing it both
ways in the same pass, several files at a time (--jobs). A file enters the new ledger only when its old hash still matches.

  missing, unreadable, mismatch   reported and left out of the new ledger; everything else is migrated

On an SSH target the migration runs there as a job of its own. This command starts it and follows it. If the
connection drops, or this command is stopped, the job carries on: run the same command again to follow it, or
with --stop to stop it. A stopped migration continues where it was when it is started again.

No haul can start on the root while it runs. When every entry was looked at, the old ledger is moved to
.haulpass/ in the root as a backup, and the profile's "hash" has to be set to the new one. Until then haulpass
refuses to work on the root, so the two cannot drift apart.

--hash (or the profile) names the hash the ledger has now; --new-hash the one it moves to.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			s, err := settings(cmd, profile)
			if err != nil {
				return err
			}
			switch job {
			case "run":
				return migrateRun(cmd, s, to, jobs)
			case "serve":
				return migrateServe(cmd, s, to, jobs)
			case "stop":
				return migrateStop(cmd, s)
			}
			rep := newReporter(cmd, asJSON, "migrating")
			if stop {
				if *s.To == "local" {
					return errors.New("a migration on this machine runs in its own terminal: stop it there with Ctrl+C")
				}
				args := append([]string{"ledger", "migrate"}, libraryArgs(s)...)
				err := onTarget(cmd, s, acceptNew, append(args, "--job", "stop"), nil, rep.emit)
				rep.done()
				return err
			}
			if to == "" {
				return errors.New("give --new-hash: sha256, xxh3-128 or blake3")
			}
			var newName, backup, remoteErr string
			seen, already := false, -1
			emit := func(e audit.Event) {
				seen = true
				switch {
				case e.Kind == audit.Already && !asJSON:
					newName, already = e.Path, e.Done
				case e.Kind == "error":
					remoteErr = e.Message
				case e.Kind == audit.Migrated && !asJSON:
					newName, backup = e.Path, e.Message
				default:
					rep.emit(e)
				}
			}
			start := time.Now()
			if *s.To == "local" {
				ctx, cancel := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
				_, err = library(s).Migrate(ctx, to, jobs, emit)
				cancel()
			} else {
				args := append([]string{"ledger", "migrate"}, libraryArgs(s)...)
				args = append(args, "--new-hash", to, "--jobs", strconv.Itoa(jobs), "--job", "serve")
				if err = onTarget(cmd, s, acceptNew, args, nil, emit); err != nil && seen {
					err = fmt.Errorf("%w\nthe migration keeps running on the target: run the same command again to follow it, or add --stop to stop it", err)
				}
			}
			rep.done()
			switch {
			case err != nil:
				return err
			case asJSON && remoteErr != "":
				return errors.New(remoteErr)
			case asJSON:
				return nil
			case already >= 0:
				fmt.Fprintf(rep.errOut, "this root is already on %s: %s holds %d entries, nothing to migrate\n", to, newName, already)
				fmt.Fprintf(rep.errOut, "now set hash = %q in the profile (or pass --hash %s)\n", to, to)
				return nil
			case newName == "" && remoteErr != "":
				return errors.New(remoteErr)
			case newName == "":
				return errors.New("the target stopped before the migration finished; run it again to continue")
			}
			fmt.Fprintf(rep.errOut, "%d of %d entries migrated to %s, %s read, %d left out, in %s\n",
				rep.summary.Done, rep.summary.Total, newName, human(rep.summary.Bytes), rep.bad, time.Since(start).Round(time.Millisecond))
			fmt.Fprintf(rep.errOut, "the old ledger is kept as %s in the root\n", backup)
			fmt.Fprintf(rep.errOut, "now set hash = %q in the profile (or pass --hash %s)\n", to, to)
			if rep.bad > 0 {
				return fmt.Errorf("%d files were left out of the new ledger: haul them again with --overwrite to stamp them", rep.bad)
			}
			return nil
		},
	}
	f := cmd.Flags()
	f.StringVar(&profile, "profile", "", "profile to use")
	settingFlags(cmd)
	f.StringVar(&to, "new-hash", "", "hash to move the ledger to")
	f.IntVar(&jobs, "jobs", 0, "files read at the same time on the target (0: one per processor there, 16 at most)")
	f.BoolVar(&stop, "stop", false, "stop the migration running on the target; starting it again continues it")
	f.BoolVar(&asJSON, "json", false, "print events as JSON lines")
	f.BoolVar(&acceptNew, "accept-new-host-key", false, "record the key of a host not yet in known_hosts")
	f.StringVar(&job, "job", "", "")
	_ = f.MarkHidden("job")
	return cmd
}

func migrateLog(s config.Settings) string {
	return filepath.Join(*s.Root, agent.StateDir, "migrate.log")
}

// migrating reports whether a migration job holds the root, and the note it left: pid, start time, new hash.
func migrating(lib audit.Library) (held, ours bool, note []string) {
	held, note = lib.Holder()
	return held, held && len(note) > 0 && note[0] == audit.MigrateJob, note
}

// migrateRun is the job itself, on the target: its events go to stdout, which is the job's log file.
func migrateRun(cmd *cobra.Command, s config.Settings, to string, jobs int) error {
	ctx, cancel := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	enc := json.NewEncoder(cmd.OutOrStdout())
	_, err := library(s).Migrate(ctx, to, jobs, func(e audit.Event) { _ = enc.Encode(e) })
	return err
}

// migrateServe runs on the target for a client: it starts the job unless one is running, then passes the job's
// log on until the job ends. Losing the client ends this process, not the job.
func migrateServe(cmd *cobra.Command, s config.Settings, to string, jobs int) error {
	if _, err := hashes.New(to); err != nil {
		return err
	}
	lib, log := library(s), migrateLog(s)
	held, ours, note := migrating(lib)
	oldName := text(s.Ledger, ledger.DefaultName(hashes.Name(text(s.Hash, ""))))
	switch {
	case held && !ours:
		return errors.New("a transfer holds the root: migrate when it has finished")
	case ours && len(note) > 3 && note[3] != to:
		return fmt.Errorf("a migration to %s is already running on this root", note[3])
	case ours:
	case ledger.Other(*s.Root, oldName) == ledger.DefaultName(to) && logged(log, audit.Migrated):
		// it finished while nobody was following: the log tells how it went
	default:
		if err := os.MkdirAll(filepath.Dir(log), 0o755); err != nil {
			return err
		}
		args := append([]string{"ledger", "migrate"}, libraryArgs(s)...)
		exited, err := detach(append(args, "--new-hash", to, "--jobs", strconv.Itoa(jobs), "--job", "run"), log)
		if err != nil {
			return err
		}
		for started := false; !started; {
			select {
			case <-exited:
				started = true
			case <-time.After(50 * time.Millisecond):
				_, started, _ = migrating(lib)
			}
		}
	}
	return follow(cmd.OutOrStdout(), log, lib)
}

func logged(log, kind string) bool {
	b, _ := os.ReadFile(log)
	return bytes.Contains(b, []byte(`"kind":"`+kind+`"`))
}

// follow copies the job's log to out as it grows and returns when the job no longer holds the root. A line that
// is not an event is what the job printed when it failed; it travels as an error event.
func follow(out io.Writer, log string, lib audit.Library) error {
	f, err := os.Open(log)
	if err != nil {
		return err
	}
	defer f.Close()
	var pending []byte
	buf := make([]byte, 64<<10)
	for {
		_, running, _ := migrating(lib)
		for {
			n, err := f.Read(buf)
			pending = append(pending, buf[:n]...)
			if n == 0 || err != nil {
				break
			}
		}
		for {
			i := bytes.IndexByte(pending, '\n')
			if i < 0 {
				break
			}
			line := bytes.TrimSpace(pending[:i])
			pending = pending[i+1:]
			var e audit.Event
			switch {
			case len(line) == 0:
				continue
			case json.Unmarshal(line, &e) != nil || e.Kind == "":
				line, _ = json.Marshal(audit.Event{Kind: "error", Message: strings.TrimPrefix(string(line), "error: ")})
			}
			if _, err := out.Write(append(line, '\n')); err != nil {
				return err
			}
		}
		if !running {
			return nil
		}
		time.Sleep(300 * time.Millisecond)
	}
}

// migrateStop asks the job to stop. It saves what it has and ends; starting the migration again continues it.
func migrateStop(cmd *cobra.Command, s config.Settings) error {
	lib := library(s)
	say := func(msg string) error {
		return json.NewEncoder(cmd.OutOrStdout()).Encode(audit.Event{Kind: "note", Message: msg})
	}
	_, ours, note := migrating(lib)
	if !ours || len(note) < 2 {
		return say("no migration is running on this root")
	}
	pid, err := strconv.Atoi(note[1])
	if err != nil {
		return fmt.Errorf("the lock names no process: %q", strings.Join(note, " "))
	}
	if err := terminate(pid); err != nil {
		return err
	}
	for i := 0; i < 200; i++ {
		if _, ours, _ = migrating(lib); !ours {
			return say("the migration stopped; what it finished is kept, and starting it again continues it")
		}
		time.Sleep(100 * time.Millisecond)
	}
	return errors.New("the migration was asked to stop but still holds the root")
}
