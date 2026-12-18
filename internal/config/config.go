// Package config reads and writes the config file: a base, named profiles, and standalone profile files it refers to.
package config

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/pelletier/go-toml/v2"

	"github.com/snskArora/haulpass/internal/hashes"
)

// Settings is one set of configs. A nil field is unset and falls through to the layer below.
type Settings struct {
	File          *string  `toml:"file,omitempty" ask:"-"`
	To            *string  `toml:"to,omitempty" ask:"Target, as user@host[:port] or \"local\""`
	Root          *string  `toml:"root,omitempty" ask:"Absolute root folder on the target"`
	Dest          *string  `toml:"dest,omitempty" ask:"Default folder below the root to send into"`
	Hash          *string  `toml:"hash,omitempty" ask:"Ledger hash: sha256, xxh3-128 or blake3"`
	Ledger        *string  `toml:"ledger,omitempty" ask:"Ledger file name in the root (empty for .manifest.<hash>)"`
	Streams       *int     `toml:"streams,omitempty" ask:"Parallel connections"`
	ChunkSize     *string  `toml:"chunk_size,omitempty" ask:"Chunk size, for example 16MiB"`
	Memory        *string  `toml:"memory,omitempty" ask:"Cap on transfer buffers, for example 1GiB"`
	MinFree       *string  `toml:"min_free,omitempty" ask:"Space that must stay free on the target, for example 50GiB"`
	RequirePaths  []string `toml:"require_paths,omitempty" ask:"Paths that must exist on the target, comma separated"`
	Compression   *string  `toml:"compression,omitempty" ask:"Compression: auto, on or off"`
	Level         *int     `toml:"level,omitempty" ask:"zstd level (the starting level in auto)"`
	LevelMin      *int     `toml:"level_min,omitempty" ask:"Lowest level auto may use"`
	LevelMax      *int     `toml:"level_max,omitempty" ask:"Highest level auto may use"`
	BatchBelow    *string  `toml:"batch_below,omitempty" ask:"Files smaller than this travel in batches, for example 5MiB"`
	CompressAbove *string  `toml:"compress_above,omitempty" ask:"Files larger than this are tested for compression, for example 64MiB"`
	NoCompress    []string `toml:"no_compress,omitempty" ask:"File types never tested for compression, comma separated (\"none\" tests every type)"`
	Limit         *string  `toml:"limit,omitempty" ask:"Bandwidth cap per second, for example 20MiB (empty for none)"`
	TrashDays     *float64 `toml:"trash_days,omitempty" ask:"Days a replaced file stays in the trash (0 deletes at once)"`
	VerifyDays    *float64 `toml:"verify_days,omitempty" ask:"Housekeeping verifies the whole library when the last check is older than this many days (0 or empty: never)"`
	Housekeeping  *string  `toml:"housekeeping,omitempty" ask:"When the housekeeping timer runs, as a systemd calendar time (empty for daily)"`
	Plugins       []string `toml:"plugins,omitempty" ask:"Plugins to run: built-in names or absolute paths of plugin programs, comma separated"`
	AfterHaul     *string  `toml:"after_haul,omitempty" ask:"Command to run on this machine after a haul that stamped files (empty for none)"`
	AgentPath     *string  `toml:"agent_path,omitempty" ask:"haulpass binary on the target"`
	// Plugin holds each plugin's own settings, [profile.<name>.plugin.<plugin name>].
	Plugin     map[string]map[string]string `toml:"plugin,omitempty" ask:"-"`
	KnownHosts *string                      `toml:"known_hosts,omitempty" ask:"known_hosts file (empty for ~/.ssh/known_hosts)"`
	// Scan is the [scan] section: what "customs --scan" walks when it looks for untracked files.
	Scan Scan `toml:"scan,omitempty"`
}

type Scan struct {
	Docks    []string `toml:"docks,omitempty" ask:"Scan: folders below the root to walk for untracked files, comma separated (empty for the whole root)"`
	Embargos []string `toml:"embargos,omitempty" ask:"Scan: files and folders to leave out, as paths below the root or names with * and ?, comma separated (empty for none)"`
}

// File is the main config file.
type File struct {
	Default  string              `toml:"default"`
	Profiles []string            `toml:"profiles"`
	Base     Settings            `toml:"base"`
	Profile  map[string]Settings `toml:"profile"`
}

var nameRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]*$`)

func ValidName(name string) error {
	if !nameRE.MatchString(name) {
		return fmt.Errorf("profile name %q: use letters, digits, - and _", name)
	}
	return nil
}

// DefaultPath is where the main config file lives unless HAULPASS_CONFIG or --config says otherwise.
func DefaultPath() (string, error) {
	if p := os.Getenv("HAULPASS_CONFIG"); p != "" {
		return p, nil
	}
	dir, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "haulpass", "config.toml"), nil
}

func decode(data []byte, v any) error {
	d := toml.NewDecoder(bytes.NewReader(data))
	d.DisallowUnknownFields()
	if err := d.Decode(v); err != nil {
		var strict *toml.StrictMissingError
		if errors.As(err, &strict) {
			return fmt.Errorf("unknown keys:\n%s", strict.String())
		}
		return err
	}
	return nil
}

// Load reads and checks the main file. A missing file is an error wrapping fs.ErrNotExist.
func Load(path string) (*File, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return parse(path, data)
}

func parse(path string, data []byte) (*File, error) {
	f := &File{}
	if err := decode(data, f); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	if f.Base.File != nil {
		return nil, fmt.Errorf("%s: [base] cannot refer to a file", path)
	}
	for _, n := range f.Profiles {
		if err := ValidName(n); err != nil {
			return nil, fmt.Errorf("%s: %w", path, err)
		}
		if _, ok := f.Profile[n]; !ok {
			return nil, fmt.Errorf("%s: profile %q is listed but has no [profile.%s] section", path, n, n)
		}
	}
	for n := range f.Profile {
		if !slices.Contains(f.Profiles, n) {
			return nil, fmt.Errorf("%s: [profile.%s] is not in the profiles list", path, n)
		}
	}
	if f.Default != "" && !slices.Contains(f.Profiles, f.Default) {
		return nil, fmt.Errorf("%s: default profile %q is not in the profiles list", path, f.Default)
	}
	return f, nil
}

// LoadStandalone reads a profile file referenced from the main file. The path must be absolute.
func LoadStandalone(path string) (Settings, error) {
	var s Settings
	if !filepath.IsAbs(path) {
		return s, fmt.Errorf("profile file %q must be an absolute path", path)
	}
	fi, err := os.Stat(path)
	if err != nil {
		return s, err
	}
	if !fi.Mode().IsRegular() {
		return s, fmt.Errorf("profile file %q is not a regular file", path)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return s, err
	}
	if err := decode(data, &s); err != nil {
		return s, fmt.Errorf("%s: %w", path, err)
	}
	if s.File != nil {
		return s, fmt.Errorf("%s: a profile file cannot refer to another file", path)
	}
	return s, nil
}

// Merge copies every set field of src over dst.
func Merge(dst *Settings, src Settings) {
	merge(reflect.ValueOf(dst).Elem(), reflect.ValueOf(src))
}

func merge(d, s reflect.Value) {
	for i := 0; i < s.NumField(); i++ {
		switch {
		case s.Field(i).Kind() == reflect.Struct:
			merge(d.Field(i), s.Field(i))
		case !s.Field(i).IsNil():
			d.Field(i).Set(s.Field(i))
		}
	}
}

// Resolve returns the profile's effective settings: base, then the section in the main file, then its standalone file, which wins.
func (f *File) Resolve(name string) (Settings, error) {
	p, ok := f.Profile[name]
	if !ok {
		return Settings{}, fmt.Errorf("no profile %q (have: %s)", name, strings.Join(f.Profiles, ", "))
	}
	out := Settings{}
	Merge(&out, f.Base)
	Merge(&out, p)
	if p.File != nil {
		fs, err := LoadStandalone(*p.File)
		if err != nil {
			return out, fmt.Errorf("profile %q: %w", name, err)
		}
		Merge(&out, fs)
	}
	out.File = nil
	if err := out.Validate(); err != nil {
		return out, fmt.Errorf("profile %q: %w", name, err)
	}
	return out, nil
}

// Validate checks effective settings.
func (s Settings) Validate() error {
	var bad []string
	if s.To == nil || *s.To == "" {
		bad = append(bad, "to is not set")
	}
	switch {
	case s.Root == nil || *s.Root == "":
		bad = append(bad, "root is not set")
	case !strings.HasPrefix(*s.Root, "/"):
		bad = append(bad, "root must be an absolute path")
	}
	if s.Hash != nil {
		if _, err := hashes.New(*s.Hash); err != nil {
			bad = append(bad, err.Error())
		}
	}
	if s.Compression != nil && !slices.Contains([]string{"auto", "on", "off"}, *s.Compression) {
		bad = append(bad, "compression must be auto, on or off")
	}
	for key, v := range map[string]*string{"chunk_size": s.ChunkSize, "memory": s.Memory, "min_free": s.MinFree, "batch_below": s.BatchBelow, "compress_above": s.CompressAbove, "limit": s.Limit} {
		if v != nil {
			if _, err := ParseSize(*v); err != nil {
				bad = append(bad, key+": "+err.Error())
			}
		}
	}
	if s.ChunkSize != nil {
		if n, err := ParseSize(*s.ChunkSize); err == nil && (n < 64<<10 || n > 64<<20) {
			bad = append(bad, "chunk_size must be between 64KiB and 64MiB")
		}
	}
	if s.Streams != nil && (*s.Streams < 1 || *s.Streams > 64) {
		bad = append(bad, "streams must be between 1 and 64")
	}
	for key, v := range map[string]*int{"level": s.Level, "level_min": s.LevelMin, "level_max": s.LevelMax} {
		if v != nil && (*v < 1 || *v > 22) {
			bad = append(bad, key+" must be between 1 and 22")
		}
	}
	if s.LevelMin != nil && s.LevelMax != nil && *s.LevelMin > *s.LevelMax {
		bad = append(bad, "level_min is above level_max")
	}
	if s.VerifyDays != nil && *s.VerifyDays < 0 {
		bad = append(bad, "verify_days cannot be negative")
	}
	if s.Housekeeping != nil && strings.ContainsAny(*s.Housekeeping, "\n\r") {
		bad = append(bad, "housekeeping must be one line")
	}
	for _, p := range s.Plugins {
		switch {
		case strings.TrimSpace(p) == "":
			bad = append(bad, "plugins has an empty entry")
		case IsPluginPath(p) && !filepath.IsAbs(p):
			bad = append(bad, "plugin program "+p+" must be given as an absolute path")
		}
	}
	if s.TrashDays != nil && *s.TrashDays < 0 {
		bad = append(bad, "trash_days cannot be negative")
	}
	if s.Ledger != nil && strings.ContainsAny(*s.Ledger, "/\\") {
		bad = append(bad, "ledger is a file name, not a path")
	}
	if len(bad) > 0 {
		slices.Sort(bad)
		return errors.New(strings.Join(bad, "; "))
	}
	return nil
}

var units = []struct {
	suffix string
	mult   uint64
}{
	{"TiB", 1 << 40}, {"GiB", 1 << 30}, {"MiB", 1 << 20}, {"KiB", 1 << 10},
	{"TB", 1e12}, {"GB", 1e9}, {"MB", 1e6}, {"KB", 1e3}, {"B", 1},
}

// ParseSize reads sizes such as 16MiB, 50GiB or a plain number of bytes.
func ParseSize(s string) (uint64, error) {
	s = strings.TrimSpace(s)
	for _, u := range units {
		if strings.HasSuffix(s, u.suffix) {
			n, err := strconv.ParseFloat(strings.TrimSpace(strings.TrimSuffix(s, u.suffix)), 64)
			if err != nil || n < 0 {
				return 0, fmt.Errorf("bad size %q", s)
			}
			return uint64(n * float64(u.mult)), nil
		}
	}
	n, err := strconv.ParseUint(s, 10, 64)
	if err != nil {
		return 0, fmt.Errorf("bad size %q (use for example 16MiB or 50GiB)", s)
	}
	return n, nil
}

// JoinList writes a list setting as one line of text. A comma inside an item is written as "\,".
func JoinList(list []string) string {
	out := make([]string, len(list))
	for i, item := range list {
		out[i] = strings.ReplaceAll(item, ",", `\,`)
	}
	return strings.Join(out, ", ")
}

// SplitList reads a list setting from text: items are separated by commas, and "\," is a comma inside an item.
func SplitList(text string) []string {
	const kept = "\x00"
	list := []string{}
	for _, p := range strings.Split(strings.ReplaceAll(text, `\,`, kept), ",") {
		if p = strings.TrimSpace(strings.ReplaceAll(p, kept, ",")); p != "" {
			list = append(list, p)
		}
	}
	return list
}

// Field is one setting as the interactive wizard sees it.
type Field struct {
	Key, Question string
	index         []int
}

// Fields lists every setting. One inside a section has a dotted key, such as scan.docks.
func Fields() []Field { return fields(reflect.TypeOf(Settings{}), "", nil) }

func fields(t reflect.Type, prefix string, at []int) []Field {
	var out []Field
	for i := 0; i < t.NumField(); i++ {
		q := t.Field(i).Tag.Get("ask")
		if q == "-" {
			continue
		}
		key, _, _ := strings.Cut(t.Field(i).Tag.Get("toml"), ",")
		index := append(append([]int(nil), at...), i)
		if t.Field(i).Type.Kind() == reflect.Struct {
			out = append(out, fields(t.Field(i).Type, prefix+key+".", index)...)
			continue
		}
		out = append(out, Field{Key: prefix + key, Question: q, index: index})
	}
	return out
}

// Get returns the field's value as text, and whether it is set.
func (f Field) Get(s Settings) (string, bool) {
	v := reflect.ValueOf(s).FieldByIndex(f.index)
	if v.IsNil() {
		return "", false
	}
	if v.Kind() == reflect.Slice {
		return JoinList(v.Interface().([]string)), true
	}
	return fmt.Sprint(v.Elem().Interface()), true
}

// Set parses text into the field. Clear unsets it.
func (f Field) Set(s *Settings, text string) error {
	v := reflect.ValueOf(s).Elem().FieldByIndex(f.index)
	switch v.Interface().(type) {
	case *string:
		v.Set(reflect.ValueOf(&text))
	case *int:
		n, err := strconv.Atoi(strings.TrimSpace(text))
		if err != nil {
			return fmt.Errorf("%s needs a whole number", f.Key)
		}
		v.Set(reflect.ValueOf(&n))
	case *float64:
		n, err := strconv.ParseFloat(strings.TrimSpace(text), 64)
		if err != nil {
			return fmt.Errorf("%s needs a number", f.Key)
		}
		v.Set(reflect.ValueOf(&n))
	case []string:
		v.Set(reflect.ValueOf(SplitList(text)))
	}
	return nil
}

func (f Field) Clear(s *Settings) {
	v := reflect.ValueOf(s).Elem().FieldByIndex(f.index)
	v.Set(reflect.Zero(v.Type()))
}

// IsPluginPath says whether an entry of plugins names a program, not a built-in plugin.
func IsPluginPath(entry string) bool {
	return strings.ContainsAny(entry, `/\`) || filepath.IsAbs(entry)
}
