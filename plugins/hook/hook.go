// Package hook is the built-in plugin behind the after_haul setting: it runs one command on the client after a haul.
package hook

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"strings"

	"github.com/snskArora/haulpass/plugin"
)

const Name = "hook"

func init() { plugin.Register(Name, func() plugin.Plugin { return &Hook{} }) }

type Hook struct{ command string }

func (*Hook) Name() string { return Name }

func (h *Hook) Configure(settings map[string]string, _ plugin.Asker) error {
	h.command = strings.TrimSpace(settings["command"])
	if h.command == "" {
		return errors.New("no command given")
	}
	return nil
}

// AfterHaul runs the command when at least one file was stamped. The stamped paths arrive on its stdin, one per
// line, and the haul is described in HAULPASS_* environment variables.
func (h *Hook) AfterHaul(ctx context.Context, r plugin.Report) (string, error) {
	if len(r.Stamped) == 0 {
		return "", nil
	}
	shell, flag := "sh", "-c"
	if runtime.GOOS == "windows" {
		shell, flag = "cmd", "/C"
	}
	cmd := exec.CommandContext(ctx, shell, flag, h.command)
	cmd.Stdin = strings.NewReader(strings.Join(r.Stamped, "\n") + "\n")
	cmd.Env = append(os.Environ(),
		"HAULPASS_PROFILE="+r.Profile, "HAULPASS_TARGET="+r.Target, "HAULPASS_ROOT="+r.Root, "HAULPASS_DEST="+r.Dest,
		fmt.Sprintf("HAULPASS_STAMPED=%d", len(r.Stamped)), fmt.Sprintf("HAULPASS_BYTES=%d", r.Bytes))
	out, err := cmd.CombinedOutput()
	note := strings.TrimSpace(string(out))
	if len(note) > 300 {
		note = note[:300] + "..."
	}
	if err != nil {
		return "", fmt.Errorf("%w: %s", err, note)
	}
	if note == "" {
		note = "command finished"
	}
	return note, nil
}
