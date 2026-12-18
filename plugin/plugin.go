// Package plugin is the interface between haulpass and its plugins. A plugin has a name and implements one or
// more of the extension interfaces below. It reaches haulpass in one of two ways:
//
//   - built in: its package calls Register from init and is imported by the haulpass being built;
//   - as a program: any executable that speaks the protocol in README.md; a profile names it by path. A Go
//     program gets there by passing its Plugin to Serve.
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
	Profile string `json:"profile"`
	Target  string `json:"target"`
	Root    string `json:"root"`
	Dest    string `json:"dest"`
	// Stamped lists the files this haul stamped, as paths below Root.
	Stamped []string `json:"stamped"`
	Skipped int      `json:"skipped"`
	Failed  int      `json:"failed"`
	Bytes   uint64   `json:"bytes"`
}

// AfterHauler runs on the client once a haul is over. The note it returns is shown to the user.
type AfterHauler interface {
	AfterHaul(ctx context.Context, r Report) (note string, err error)
}

var (
	mu        sync.Mutex
	factories = map[string]func() Plugin{}
)

// Register makes a built-in plugin available under its name. Each use gets a new value from the factory.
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
		return nil, fmt.Errorf("no plugin named %q is built into this haulpass (built in: %v); a plugin that is a program is named by its absolute path", name, Names())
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
