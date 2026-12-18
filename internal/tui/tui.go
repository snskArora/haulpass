// Package tui is the full-screen front end: local files on the left, the target on the right, a queue of hauls below.
package tui

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/charmbracelet/bubbles/textinput"
	tea "github.com/charmbracelet/bubbletea"

	"github.com/snskArora/haulpass/internal/config"
	"github.com/snskArora/haulpass/internal/hauler"
	"github.com/snskArora/haulpass/internal/transport"
	"github.com/snskArora/haulpass/plugin"
)

// Deps is what the command line hands the interface.
type Deps struct {
	Version  string
	File     *config.File
	Profile  string
	Settings config.Settings
	StartDir string
	// Dialer builds the way to the target; password is only called for an SSH target.
	Dialer  func(s config.Settings, password func() (string, error)) (transport.Dialer, error)
	Options func(config.Settings) (hauler.Options, error)
	// Explain, when set, adds advice to a connection error.
	Explain func(error) error
	// AfterHaul, when set, runs the profile's plugins for a finished haul and returns lines for the log.
	AfterHaul func(s config.Settings, profile string, r plugin.Report) []string
	// Log, when set, receives every line of the log panel, for a log file.
	Log func(line string)
}

type pane int

const (
	localPane pane = iota
	remotePane
)

type modal int

const (
	noModal modal = iota
	passwordModal
	folderModal
	conflictModal
	profileModal
	settingsModal
	editModal
	helpModal
	quitModal
)

type localEntry struct {
	name string
	dir  bool
	size uint64
}

type list struct {
	cursor, top int
}

func (l *list) move(by, n, rows int) {
	l.cursor = min(max(l.cursor+by, 0), max(n-1, 0))
	l.frame(rows)
}

func (l *list) frame(rows int) {
	if rows < 1 {
		rows = 1
	}
	if l.cursor < l.top {
		l.top = l.cursor
	}
	if l.cursor >= l.top+rows {
		l.top = l.cursor - rows + 1
	}
}

type Model struct {
	deps     Deps
	settings config.Settings
	profile  string
	w, h     int
	focus    pane

	dir      string
	local    []localEntry
	localErr error
	ll       list
	hidden   bool
	selected map[string]bool

	rel       string
	remote    []hauler.Entry
	remoteErr error
	loading   bool
	rl        list
	fresh     map[string]bool

	gen       int
	browser   *hauler.Browser
	dialer    transport.Dialer
	opt       hauler.Options
	passwords map[string]string

	modal    modal
	input    textinput.Model
	notice   string
	pick     int
	dirty    bool
	conflict *job

	jobs   []*job
	nextID int
	log    []string
	logOff int
	// mouseOff: the mouse is left to the terminal, so text can be selected and copied
	mouseOff bool
}

type connectedMsg struct {
	gen     int
	browser *hauler.Browser
	err     error
}

type pluginMsg []string

type listedMsg struct {
	gen     int
	rel     string
	entries []hauler.Entry
	err     error
}

func New(d Deps) *Model {
	m := &Model{deps: d, settings: d.Settings, profile: d.Profile, dir: d.StartDir, w: 100, h: 30,
		selected: map[string]bool{}, fresh: map[string]bool{}, passwords: map[string]string{}}
	if m.dir == "" {
		m.dir, _ = os.Getwd()
	}
	if m.settings.Dest != nil {
		m.rel = strings.Trim(filepath.ToSlash(*m.settings.Dest), "/")
	}
	m.readLocal()
	return m
}

// Run shows the interface until the user quits.
func Run(d Deps) error {
	m := New(d)
	_, err := tea.NewProgram(m, tea.WithAltScreen(), tea.WithMouseCellMotion()).Run()
	m.closeBrowser()
	return err
}

func (m *Model) Init() tea.Cmd { return m.connect() }

func (m *Model) target() string {
	if m.settings.To == nil {
		return ""
	}
	return *m.settings.To
}

func (m *Model) say(line string) {
	m.log = append(m.log, line)
	if m.deps.Log != nil {
		m.deps.Log(line)
	}
	if len(m.log) > 500 {
		m.log = m.log[len(m.log)-500:]
	}
	if m.logOff > 0 {
		m.logOff++
	}
}

func (m *Model) scrollLog(by int) { m.logOff = max(m.logOff+by, 0) }

func (m *Model) readLocal() {
	m.local, m.localErr = nil, nil
	ents, err := os.ReadDir(m.dir)
	if err != nil {
		m.localErr = err
		return
	}
	for _, e := range ents {
		if !m.hidden && strings.HasPrefix(e.Name(), ".") {
			continue
		}
		fi, err := os.Stat(filepath.Join(m.dir, e.Name()))
		if err != nil || (!fi.IsDir() && !fi.Mode().IsRegular()) {
			continue
		}
		le := localEntry{name: e.Name(), dir: fi.IsDir()}
		if !le.dir {
			le.size = uint64(fi.Size())
		}
		m.local = append(m.local, le)
	}
	sort.Slice(m.local, func(i, j int) bool {
		if m.local[i].dir != m.local[j].dir {
			return m.local[i].dir
		}
		return strings.ToLower(m.local[i].name) < strings.ToLower(m.local[j].name)
	})
	m.ll.move(0, len(m.local), m.rows())
}

func (m *Model) closeBrowser() {
	if m.browser != nil {
		b := m.browser
		m.browser = nil
		go b.Close()
	}
}

// connect opens the read-only stream the right pane browses with, asking for the password first when it is needed.
func (m *Model) connect() tea.Cmd {
	m.closeBrowser()
	m.gen++
	m.remote, m.remoteErr, m.loading, m.dialer = nil, nil, false, nil
	if err := m.settings.Validate(); err != nil {
		m.remoteErr = err
		return nil
	}
	target := m.target()
	if target == "" || m.settings.Root == nil {
		m.remoteErr = errors.New("this profile names no target or root: press e to set them for this session")
		return nil
	}
	pw, known := m.passwords[target]
	if target != "local" && !known {
		return m.ask(passwordModal, "", true)
	}
	d, err := m.deps.Dialer(m.settings, func() (string, error) { return pw, nil })
	if err == nil {
		m.opt, err = m.deps.Options(m.settings)
	}
	if err != nil {
		m.remoteErr = err
		return nil
	}
	m.dialer, m.loading = d, true
	gen, opt := m.gen, m.opt
	return func() tea.Msg {
		b, err := hauler.Browse(context.Background(), d, opt)
		return connectedMsg{gen, b, err}
	}
}

func (m *Model) isFresh(rel string) bool {
	for p := rel; p != "" && p != "."; p = path.Dir(p) {
		if m.fresh[p] {
			return true
		}
	}
	return false
}

func (m *Model) listRemote() tea.Cmd {
	if m.browser == nil {
		return nil
	}
	if m.isFresh(m.rel) {
		m.remote, m.remoteErr, m.loading = nil, nil, false
		return nil
	}
	m.loading = true
	b, gen, rel := m.browser, m.gen, m.rel
	return func() tea.Msg {
		ents, err := b.List(rel)
		return listedMsg{gen, rel, ents, err}
	}
}

func (m *Model) ask(kind modal, value string, secret bool) tea.Cmd {
	m.input = textinput.New()
	m.input.SetValue(value)
	m.input.CursorEnd()
	m.input.Width = 50
	if secret {
		m.input.EchoMode = textinput.EchoPassword
	}
	m.modal = kind
	return m.input.Focus()
}

func (m *Model) active() *job {
	for _, j := range m.jobs {
		if j.state == running {
			return j
		}
	}
	return nil
}

func (m *Model) startNext() tea.Cmd {
	if m.active() != nil {
		return nil
	}
	for _, j := range m.jobs {
		if j.state == queued {
			m.say(fmt.Sprintf("haul %d started -> %s", j.id, j.at))
			return j.launch()
		}
	}
	return nil
}

// where is rel as an absolute path on the target.
func (m *Model) where(rel string) string {
	root := "/"
	if m.settings.Root != nil {
		root = *m.settings.Root
	}
	return path.Join(root, rel)
}

// enqueue turns the whole selection into one haul into the open target folder. A chosen file lands there under
// its name and a chosen folder as a folder of the same name, so plugins run once for everything picked together.
func (m *Model) enqueue() tea.Cmd {
	if m.dialer == nil {
		m.notice = "not connected to the target"
		return nil
	}
	var picked []string
	for p := range m.selected {
		picked = append(picked, p)
	}
	if len(picked) == 0 && m.ll.cursor < len(m.local) {
		picked = []string{filepath.Join(m.dir, m.local[m.ll.cursor].name)}
	}
	sort.Strings(picked)
	var sources []string
	for _, p := range picked {
		if _, err := os.Stat(p); err != nil {
			m.say("left out  " + p + "  " + err.Error())
			continue
		}
		sources = append(sources, p)
	}
	if len(sources) > 0 {
		opt := m.opt
		opt.KeepNames = true
		m.nextID++
		m.jobs = append(m.jobs, &job{id: m.nextID, sources: sources, dest: m.rel, at: m.where(m.rel),
			dialer: m.dialer, opt: opt, settings: m.settings, profile: m.profile})
		m.say(fmt.Sprintf("haul %d queued: %d source(s) -> %s", m.nextID, len(sources), m.where(m.rel)))
	}
	m.selected = map[string]bool{}
	m.notice = ""
	return m.startNext()
}

func text(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

// Update handles one message, then opens the prompt for a refused haul if one is waiting and nothing else is open.
func (m *Model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	cmd := m.update(msg)
	if m.modal == noModal {
		for _, j := range m.jobs {
			if j.state == conflicted {
				m.conflict, m.modal = j, conflictModal
				break
			}
		}
	}
	return m, cmd
}

func (m *Model) update(msg tea.Msg) tea.Cmd {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.w, m.h = msg.Width, msg.Height
		m.ll.frame(m.rows())
		m.rl.frame(m.rows())
	case connectedMsg:
		if msg.gen != m.gen {
			if msg.browser != nil {
				go msg.browser.Close()
			}
			return nil
		}
		m.loading = false
		if msg.err != nil {
			if strings.Contains(msg.err.Error(), "unable to authenticate") {
				delete(m.passwords, m.target())
				m.notice = "the target refused that password"
				return m.ask(passwordModal, "", true)
			}
			m.remoteErr = msg.err
			if m.deps.Explain != nil {
				m.remoteErr = m.deps.Explain(msg.err)
			}
			return nil
		}
		m.browser = msg.browser
		return tea.Batch(m.listRemote(), m.startNext())
	case listedMsg:
		if msg.gen != m.gen || msg.rel != m.rel {
			return nil
		}
		m.loading, m.remote, m.remoteErr = false, msg.entries, msg.err
		if msg.err != nil && strings.Contains(msg.err.Error(), "no such file or directory") {
			// a destination that does not exist yet, such as a profile's dest before its first haul
			m.fresh[msg.rel], m.remoteErr = true, nil
		}
		m.rl.move(0, len(m.remote), m.rows())
	case pluginMsg:
		for _, line := range msg {
			m.say(line)
		}
	case jobMsg:
		return m.onJob(msg)
	case tea.MouseMsg:
		if m.modal == noModal {
			return m.onMouse(msg)
		}
	case tea.KeyMsg:
		if m.modal != noModal {
			return m.onModalKey(msg)
		}
		return m.onKey(msg)
	}
	return nil
}

func (m *Model) onJob(msg jobMsg) tea.Cmd {
	j := msg.j
	for _, v := range msg.batch {
		switch v := v.(type) {
		case hauler.Event:
			if line := j.apply(v); line != "" {
				m.say(line)
			}
		case jobDone:
			j.res, j.err = v.res, v.err
			var ce *hauler.ConflictError
			took := clock(time.Since(j.start))
			switch {
			case errors.As(v.err, &ce):
				j.state = conflicted
				m.say(fmt.Sprintf("haul %d: %d stamped, %d skipped in %s; %d held back, the target has other content there", j.id, j.done, j.skipped, took, len(ce.Paths)))
			case v.err != nil && j.state == cancelled:
				m.say(fmt.Sprintf("haul %d cancelled; what reached the target is kept for a later run", j.id))
			case v.err != nil:
				j.state = failed
				m.say(fmt.Sprintf("haul %d failed: %s", j.id, strings.ReplaceAll(v.err.Error(), "\n", " ")))
			default:
				j.state = finished
				for p := j.dest; p != "" && p != "."; p = path.Dir(p) {
					delete(m.fresh, p)
				}
				line := fmt.Sprintf("haul %d done: %d stamped, %d skipped in %s", j.id, j.done, j.skipped, took)
				if v.res != nil && v.res.Raw > 0 {
					line += fmt.Sprintf(", %s sent as %s over %d stream(s)", human(v.res.Raw), human(v.res.Wire), v.res.Streams)
				}
				m.say(line)
			}
			return tea.Batch(m.startNext(), m.listRemote(), m.plugins(j))
		}
	}
	return j.wait()
}

func (m *Model) plugins(j *job) tea.Cmd {
	if m.deps.AfterHaul == nil || len(j.stamped) == 0 {
		return nil
	}
	s, profile := j.settings, j.profile
	r := plugin.Report{Profile: profile, Target: text(s.To), Root: text(s.Root), Dest: j.dest, Stamped: j.stamped,
		Skipped: j.skipped, Failed: j.bad, Bytes: j.stampedBytes}
	return func() tea.Msg { return pluginMsg(m.deps.AfterHaul(s, profile, r)) }
}

func (m *Model) openLocal() {
	if m.ll.cursor >= len(m.local) || !m.local[m.ll.cursor].dir {
		return
	}
	m.dir = filepath.Join(m.dir, m.local[m.ll.cursor].name)
	m.ll = list{}
	m.readLocal()
}

func (m *Model) upLocal() {
	from := filepath.Base(m.dir)
	parent := filepath.Dir(m.dir)
	if parent == m.dir {
		return
	}
	m.dir, m.ll = parent, list{}
	m.readLocal()
	for i, e := range m.local {
		if e.name == from {
			m.ll.cursor = i
		}
	}
	m.ll.frame(m.rows())
}

func (m *Model) openRemote() tea.Cmd {
	if m.rl.cursor >= len(m.remote) || !m.remote[m.rl.cursor].Dir {
		return nil
	}
	m.rel, m.rl, m.remote = path.Join(m.rel, m.remote[m.rl.cursor].Name), list{}, nil
	return m.listRemote()
}

func (m *Model) upRemote() tea.Cmd {
	if m.rel == "" {
		return nil
	}
	m.rel = path.Dir(m.rel)
	if m.rel == "." {
		m.rel = ""
	}
	m.rl, m.remote = list{}, nil
	return m.listRemote()
}

func (m *Model) onKey(k tea.KeyMsg) tea.Cmd {
	m.notice = ""
	rows := m.rows()
	l, n := &m.ll, len(m.local)
	if m.focus == remotePane {
		l, n = &m.rl, len(m.remote)
	}
	switch k.String() {
	case "ctrl+c", "q":
		if m.active() != nil {
			m.modal = quitModal
			return nil
		}
		return tea.Quit
	case "tab", "shift+tab":
		m.focus = 1 - m.focus
	case "up", "k":
		l.move(-1, n, rows)
	case "down", "j":
		l.move(1, n, rows)
	case "pgup":
		l.move(-rows, n, rows)
	case "pgdown":
		l.move(rows, n, rows)
	case "m":
		if m.mouseOff = !m.mouseOff; m.mouseOff {
			return tea.DisableMouse
		}
		return tea.EnableMouseCellMotion
	case "[":
		m.scrollLog(3)
	case "]":
		m.scrollLog(-3)
	case "home", "g":
		l.move(-n, n, rows)
	case "end", "G":
		l.move(n, n, rows)
	case "enter", "right", "l":
		if m.focus == remotePane {
			return m.openRemote()
		}
		m.openLocal()
	case "backspace", "left", "h":
		if m.focus == remotePane {
			return m.upRemote()
		}
		m.upLocal()
	case " ":
		if m.focus == localPane && m.ll.cursor < n {
			p := filepath.Join(m.dir, m.local[m.ll.cursor].name)
			if m.selected[p] {
				delete(m.selected, p)
			} else {
				m.selected[p] = true
			}
			l.move(1, n, rows)
		}
	case "a":
		if m.focus == localPane {
			all := true
			for _, e := range m.local {
				all = all && m.selected[filepath.Join(m.dir, e.name)]
			}
			for _, e := range m.local {
				if p := filepath.Join(m.dir, e.name); all {
					delete(m.selected, p)
				} else {
					m.selected[p] = true
				}
			}
		}
	case "esc":
		m.selected = map[string]bool{}
	case ".":
		m.hidden = !m.hidden
		m.readLocal()
	case "c", "f5":
		return m.enqueue()
	case "n":
		if m.browser != nil {
			m.focus = remotePane
			return m.ask(folderModal, "", false)
		}
	case "r":
		m.readLocal()
		if m.browser == nil {
			return m.connect()
		}
		return m.listRemote()
	case "x":
		if j := m.active(); j != nil {
			j.state = cancelled
			j.cancel()
		}
	case "p":
		if m.deps.File != nil && len(m.profiles()) > 0 {
			m.modal, m.pick = profileModal, 0
			for i, name := range m.profiles() {
				if name == m.profile {
					m.pick = i
				}
			}
		} else {
			m.notice = "no profiles: create one with \"haulpass config create <name>\""
		}
	case "e":
		m.modal, m.pick, m.dirty = settingsModal, 0, false
	case "?":
		m.modal = helpModal
	}
	return nil
}

func (m *Model) profiles() []string {
	if m.deps.File == nil {
		return nil
	}
	var names []string
	for name := range m.deps.File.Profile {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

func (m *Model) onModalKey(k tea.KeyMsg) tea.Cmd {
	key := k.String()
	if key == "ctrl+c" && m.active() == nil {
		return tea.Quit
	}
	switch m.modal {
	case helpModal:
		m.modal = noModal
	case quitModal:
		if key == "y" {
			for _, j := range m.jobs {
				if j.state == running {
					j.cancel()
				}
			}
			return tea.Quit
		}
		m.modal = noModal
	case conflictModal:
		j := m.conflict
		switch key {
		case "y":
			j.overwrite, j.state = true, queued
			// only the files that were held back travel again; the rest of the haul is done
			var ce *hauler.ConflictError
			if errors.As(j.err, &ce) {
				j.only = ce.Rels
			}
			m.say(fmt.Sprintf("haul %d: replacing the files that were held back, for this haul only", j.id))
		case "n", "esc":
			j.state = refused
			m.say(fmt.Sprintf("haul %d: the files held back stay as they are on the target", j.id))
		default:
			return nil
		}
		m.modal, m.conflict = noModal, nil
		return m.startNext()
	case profileModal:
		names := m.profiles()
		switch key {
		case "up", "k":
			m.pick = max(m.pick-1, 0)
		case "down", "j":
			m.pick = min(m.pick+1, len(names)-1)
		case "esc", "q":
			m.modal = noModal
		case "enter":
			if m.active() != nil {
				m.notice = "a haul is running: wait for it or cancel it with x before switching"
				m.modal = noModal
				return nil
			}
			s, err := m.deps.File.Resolve(names[m.pick])
			m.modal = noModal
			if err != nil {
				m.notice = err.Error()
				return nil
			}
			m.settings, m.profile, m.rel, m.rl, m.fresh = s, names[m.pick], "", list{}, map[string]bool{}
			if s.Dest != nil {
				m.rel = strings.Trim(filepath.ToSlash(*s.Dest), "/")
			}
			return m.connect()
		}
	case settingsModal:
		fields := config.Fields()
		switch key {
		case "up", "k":
			m.pick = max(m.pick-1, 0)
		case "down", "j":
			m.pick = min(m.pick+1, len(fields)-1)
		case "enter":
			v, _ := fields[m.pick].Get(m.settings)
			m.notice = ""
			return m.ask(editModal, v, false)
		case "esc", "q", "e":
			m.modal, m.notice = noModal, ""
			if m.dirty {
				if m.active() != nil {
					m.notice = "the running haul keeps its settings; the change applies to the next one"
				}
				return m.connect()
			}
		}
	case editModal:
		switch key {
		case "esc":
			m.modal = settingsModal
		case "enter":
			f := config.Fields()[m.pick]
			next := m.settings
			text := strings.TrimSpace(m.input.Value())
			var err error
			if text == "" {
				f.Clear(&next)
			} else {
				err = f.Set(&next, text)
			}
			if err == nil {
				err = next.Validate()
			}
			if err != nil {
				m.notice = err.Error()
				return nil
			}
			m.settings, m.dirty, m.modal, m.notice = next, true, settingsModal, ""
		default:
			var cmd tea.Cmd
			m.input, cmd = m.input.Update(k)
			return cmd
		}
	case passwordModal:
		switch key {
		case "esc":
			m.modal = noModal
			m.remoteErr = errors.New("no password given: press r to try again")
		case "enter":
			m.passwords[m.target()] = m.input.Value()
			m.modal, m.notice = noModal, ""
			m.input = textinput.New()
			return m.connect()
		default:
			var cmd tea.Cmd
			m.input, cmd = m.input.Update(k)
			return cmd
		}
	case folderModal:
		switch key {
		case "esc":
			m.modal = noModal
		case "enter":
			name := strings.Trim(strings.TrimSpace(m.input.Value()), "/")
			m.modal = noModal
			if name == "" {
				return nil
			}
			for _, part := range strings.Split(name, "/") {
				if part == "." || part == ".." || part == "" {
					m.notice = "a folder name cannot contain " + fmt.Sprintf("%q", part)
					return nil
				}
			}
			m.rel = path.Join(m.rel, name)
			exists := false
			for _, e := range m.remote {
				exists = exists || (e.Dir && e.Name == name)
			}
			if !exists {
				m.fresh[m.rel] = true
			}
			m.rl, m.remote = list{}, nil
			return m.listRemote()
		default:
			var cmd tea.Cmd
			m.input, cmd = m.input.Update(k)
			return cmd
		}
	}
	return nil
}

func (m *Model) onMouse(e tea.MouseMsg) tea.Cmd {
	g := m.geometry()
	if e.Y >= g.paneTop+g.paneH {
		switch e.Button {
		case tea.MouseButtonWheelUp:
			m.scrollLog(3)
		case tea.MouseButtonWheelDown:
			m.scrollLog(-3)
		}
		return nil
	}
	if e.Y < g.paneTop {
		return nil
	}
	p, l, n := localPane, &m.ll, len(m.local)
	if e.X >= g.leftW {
		p, l, n = remotePane, &m.rl, len(m.remote)
	}
	switch {
	case e.Button == tea.MouseButtonWheelUp:
		l.move(-3, n, g.rows)
	case e.Button == tea.MouseButtonWheelDown:
		l.move(3, n, g.rows)
	case e.Button == tea.MouseButtonLeft && e.Action == tea.MouseActionPress:
		m.focus = p
		if row := e.Y - g.paneTop - 2; row >= 0 && l.top+row < n {
			l.cursor = l.top + row
		}
	}
	return nil
}
