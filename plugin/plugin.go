// Package plugin is the interface between haulpass and its plugins. A plugin is a Go value with a name that
// implements one or more of the extension interfaces below. It reaches haulpass in one of two ways:
//
//   - compile-time: its package calls Register from init and is imported by the haulpass being built;
//   - run-time: it is built with -buildmode=plugin and exports "func New() plugin.Plugin"; a profile names the .so file.
package plugin

import (
	"context"
	"fmt"
	"sort"
	"sync"
)

type Plugin interface {
	Name() string
}

// Asker puts a question to the person at the keyboard. A secret answer is not echoed. What a plugin learns this
// way it may keep in memory for the life of the process and nowhere else.
type Asker func(question string, secret bool) (string, error)

// Configurer receives the plugin's own section of the profile, [profile.<name>.plugin.<plugin name>].
type Configurer interface {
	Configure(settings map[string]string, ask Asker) error
}

// Report describes a haul that has finished.
type Report struct {
	Profile string
	Target  string
	Root    string
	Dest    string
	// Stamped lists the files this haul stamped, as paths below Root.
	Stamped []string
	Skipped int
	Failed  int
	Bytes   uint64
}

// AfterHauler runs on the client once a haul is over. The note it returns is shown to the user.
type AfterHauler interface {
	AfterHaul(ctx context.Context, r Report) (note string, err error)
}

var (
	mu        sync.Mutex
	factories = map[string]func() Plugin{}
)

// Register makes a compile-time plugin available under its name. Each use gets a new value from the factory.
func Register(name string, factory func() Plugin) {
	mu.Lock()
	defer mu.Unlock()
	if _, dup := factories[name]; dup {
		panic("haulpass plugin registered twice: " + name)
	}
	factories[name] = factory
}

func New(name string) (Plugin, error) {
	mu.Lock()
	f := factories[name]
	mu.Unlock()
	if f == nil {
		return nil, fmt.Errorf("no plugin named %q is built into this haulpass (built in: %v); a run-time plugin is named by the path of its .so file", name, Names())
	}
	return f(), nil
}

func Names() []string {
	mu.Lock()
	defer mu.Unlock()
	var out []string
	for n := range factories {
		out = append(out, n)
	}
	sort.Strings(out)
	return out
}
