package config

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/pelletier/go-toml/v2"
)

// Example is a commented template for the main file.
const Example = `# haulpass config. Location: see "haulpass config path".

# The profile used when --profile is not given.
default = "library"

# Every profile, by name. Each needs a [profile.<name>] section below.
profiles = ["library"]

# Settings every profile inherits. A profile overrides them key by key.
[base]
streams = 4
chunk_size = "16MiB"
memory = "1GiB"
compression = "auto"   # auto, on or off
level = 3              # starting zstd level; auto moves between level_min and level_max
level_min = 2
level_max = 12
batch_below = "5MiB"
compress_above = "64MiB"
trash_days = 5
# limit = "20MiB"                 # bandwidth cap per second, all streams together
# no_compress = ["mkv", "zip"]    # replaces the built-in list of types never test-compressed; ["none"] tests all

# A profile is a set of configs. Its keys may be written here, or in a standalone file named by
# "file" (an absolute path). When both are present, the file wins.
[profile.library]
to = "user@host"
root = "/srv/library"
dest = "videos"
hash = "sha256"        # sha256, xxh3-128 or blake3
min_free = "50GiB"
require_paths = []
# file = "/home/me/somewhere/library.toml"
# verify_days = 30                # housekeeping verifies the library when the last check is older; unset: never
# housekeeping = "daily"          # when the timer from "agent install --timer" runs (systemd calendar time)
# after_haul = "notify-send haulpass \"$HAULPASS_STAMPED files stamped\""
# plugins = ["/home/me/.local/lib/haulpass/jellyfin"]   # programs that speak the plugin protocol, by absolute path

# What "customs --scan" walks when it looks for files the ledger does not know.
# [profile.library.scan]
# docks = ["films", "shows"]            # only these folders below the root; empty: the whole root
# embargos = [".Trash-1000", "*.nfo"]   # left out: paths below the root, or names with * and ?; empty: nothing

# Each plugin reads its own section.
# [profile.library.plugin.jellyfin]
# url = "http://host:8096"
`

func writeAtomic(path string, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		os.Remove(tmp)
		return err
	}
	return nil
}

// WriteStandalone writes a profile's settings to its own file.
func WriteStandalone(path string, s Settings) error {
	if !filepath.IsAbs(path) {
		return fmt.Errorf("profile file %q must be an absolute path", path)
	}
	s.File = nil
	body, err := toml.Marshal(s)
	if err != nil {
		return err
	}
	return writeAtomic(path, append([]byte("# haulpass profile. Written by \"haulpass config\"; comments added here are lost on the next update.\n\n"), body...))
}

var (
	profilesLine = regexp.MustCompile(`(?m)^profiles[ \t]*=[ \t]*\[([^\]\n]*)\][ \t]*(#.*)?$`)
	defaultLine  = regexp.MustCompile(`(?m)^default[ \t]*=.*$`)
)

// change applies edit to the main file's text and keeps the result only if it still loads; otherwise the file is left as it was.
func change(path string, edit func(old string) (string, error)) (*File, error) {
	old, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	next, err := edit(string(old))
	if err != nil {
		return nil, err
	}
	f, err := parse(path, []byte(next))
	if err != nil {
		return nil, fmt.Errorf("the change would leave the config invalid, so nothing was written: %w", err)
	}
	return f, writeAtomic(path, []byte(next))
}

// AddReference adds a profile that lives in a standalone file. Only the profiles line and a new section are
// touched, so comments elsewhere in the main file survive.
func AddReference(path, name, file string) (*File, error) {
	if err := ValidName(name); err != nil {
		return nil, err
	}
	if _, err := LoadStandalone(file); err != nil {
		return nil, err
	}
	return change(path, func(old string) (string, error) {
		section := fmt.Sprintf("\n[profile.%s]\nfile = %s\n", name, strconv.Quote(file))
		if strings.TrimSpace(old) == "" {
			return fmt.Sprintf("default = %s\nprofiles = [%s]\n\n[base]\n%s", strconv.Quote(name), strconv.Quote(name), section), nil
		}
		m := profilesLine.FindStringSubmatchIndex(old)
		if m == nil {
			return "", errors.New(`cannot find a one-line "profiles = [...]" in the config; add the profile to that list by hand`)
		}
		list := strings.TrimSpace(old[m[2]:m[3]])
		if list != "" {
			list += ", "
		}
		list += strconv.Quote(name)
		if !strings.HasSuffix(old, "\n") {
			old += "\n"
		}
		return old[:m[2]] + list + old[m[3]:] + section, nil
	})
}

// SetDefault changes the default profile, touching only that line.
func SetDefault(path, name string) (*File, error) {
	return change(path, func(old string) (string, error) {
		line := "default = " + strconv.Quote(name)
		if defaultLine.MatchString(old) {
			return defaultLine.ReplaceAllLiteralString(old, line), nil
		}
		return line + "\n" + old, nil
	})
}

// SetInline writes a profile's settings into the main file itself. The whole file is rewritten, so its comments are lost.
func SetInline(path, name string, s Settings) (*File, error) {
	if err := ValidName(name); err != nil {
		return nil, err
	}
	return change(path, func(old string) (string, error) {
		f := &File{}
		if strings.TrimSpace(old) != "" {
			var err error
			if f, err = parse(path, []byte(old)); err != nil {
				return "", err
			}
		}
		if f.Profile == nil {
			f.Profile = map[string]Settings{}
		}
		if prev, ok := f.Profile[name]; ok {
			s.File = prev.File
		}
		f.Profile[name] = s
		if !slices.Contains(f.Profiles, name) {
			f.Profiles = append(f.Profiles, name)
		}
		if f.Default == "" {
			f.Default = name
		}
		body, err := toml.Marshal(f)
		return string(body), err
	})
}
