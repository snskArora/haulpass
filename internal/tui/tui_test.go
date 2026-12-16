package tui

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/snskArora/haulpass/internal/agent"
	"github.com/snskArora/haulpass/internal/config"
	"github.com/snskArora/haulpass/internal/hauler"
	"github.com/snskArora/haulpass/internal/transport"
)

// pump runs a command and everything that follows from it, the way the program loop would.
func pump(m *Model, cmd tea.Cmd) {
	if cmd == nil {
		return
	}
	switch msg := cmd().(type) {
	case nil, tea.QuitMsg:
	case tea.BatchMsg:
		for _, c := range msg {
			pump(m, c)
		}
	default:
		if _, isKey := msg.(tea.KeyMsg); isKey {
			return
		}
		_, next := m.Update(msg)
		pump(m, next)
	}
}

func key(m *Model, keys ...string) {
	for _, k := range keys {
		var msg tea.KeyMsg
		switch k {
		case "tab":
			msg = tea.KeyMsg{Type: tea.KeyTab}
		case "enter":
			msg = tea.KeyMsg{Type: tea.KeyEnter}
		case "esc":
			msg = tea.KeyMsg{Type: tea.KeyEsc}
		case "down":
			msg = tea.KeyMsg{Type: tea.KeyDown}
		case " ":
			msg = tea.KeyMsg{Type: tea.KeySpace, Runes: []rune(" ")}
		default:
			msg = tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(k)}
		}
		_, cmd := m.Update(msg)
		pump(m, cmd)
	}
}

func str(s string) *string { return &s }

func start(t *testing.T) (m *Model, src, root string) {
	t.Helper()
	src, root = t.TempDir(), t.TempDir()
	os.MkdirAll(filepath.Join(src, "album", "deep"), 0o755)
	os.WriteFile(filepath.Join(src, "album", "one.txt"), []byte("one"), 0o644)
	os.WriteFile(filepath.Join(src, "album", "deep", "two.txt"), []byte("two"), 0o644)
	os.WriteFile(filepath.Join(src, "loose.txt"), []byte("loose"), 0o644)
	os.WriteFile(filepath.Join(src, "other.txt"), []byte("other"), 0o644)
	n := 2
	s := config.Settings{To: str("local"), Root: &root, Hash: str("sha256"), Streams: &n}
	m = New(Deps{Settings: s, StartDir: src,
		Dialer: func(config.Settings, func() (string, error)) (transport.Dialer, error) { return agent.Local{}, nil },
		Options: func(s config.Settings) (hauler.Options, error) {
			return hauler.Options{Root: *s.Root, Hash: *s.Hash, Streams: *s.Streams}, nil
		}})
	t.Cleanup(m.closeBrowser)
	m.Update(tea.WindowSizeMsg{Width: 110, Height: 34})
	pump(m, m.Init())
	if m.browser == nil || m.remoteErr != nil {
		t.Fatalf("not connected: %v", m.remoteErr)
	}
	return m, src, root
}

func read(t *testing.T, parts ...string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(parts...))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestSelectAndHaulFilesAndAFolder(t *testing.T) {
	m, _, root := start(t)
	// entries are album/, loose.txt, other.txt: pick the folder and one file, name a new target folder, haul
	key(m, " ", " ", "n")
	for _, r := range "trips" {
		key(m, string(r))
	}
	key(m, "enter")
	if m.rel != "trips" || !strings.Contains(m.View(), "new folder") || m.where(m.rel) != filepath.Join(root, "trips") || !strings.Contains(m.View(), "/trips ") {
		t.Fatalf("new folder not opened: rel=%q", m.rel)
	}
	key(m, "c")
	if len(m.jobs) != 1 || len(m.jobs[0].stamped) != 3 {
		t.Fatalf("want the whole selection as one haul, got %d hauls", len(m.jobs))
	}
	for _, j := range m.jobs {
		if j.state != finished {
			t.Fatalf("haul %d is %v: %v\n%s", j.id, j.state, j.err, strings.Join(m.log, "\n"))
		}
	}
	if read(t, root, "trips", "album", "deep", "two.txt") != "two" || read(t, root, "trips", "loose.txt") != "loose" {
		t.Fatal("content wrong on the target")
	}
	if _, err := os.Stat(filepath.Join(root, "trips", "other.txt")); err == nil {
		t.Fatal("an unselected file was hauled")
	}
	if len(m.selected) != 0 {
		t.Fatal("selection not cleared after queueing")
	}
	view := m.View()
	if !strings.Contains(view, "+ loose.txt") || !strings.Contains(view, "album/") {
		t.Fatalf("target pane does not show the stamped file after the haul:\n%s", view)
	}
}

func TestConflictAsksAndOverwritesOnlyThatHaul(t *testing.T) {
	m, src, root := start(t)
	key(m, "down", " ", "c")
	if read(t, root, "loose.txt") != "loose" {
		t.Fatal("first haul did not land")
	}
	os.WriteFile(filepath.Join(src, "loose.txt"), []byte("changed"), 0o644)
	m.ll.cursor = 1
	key(m, "r", " ", "c")
	if m.modal != conflictModal || !strings.Contains(m.View(), "loose.txt") {
		t.Fatalf("no conflict prompt; modal=%v log=%v", m.modal, m.log)
	}
	if read(t, root, "loose.txt") != "loose" {
		t.Fatal("the target changed before the user agreed")
	}
	key(m, "y")
	if read(t, root, "loose.txt") != "changed" {
		t.Fatalf("overwrite did not happen: %v", m.log)
	}
	os.WriteFile(filepath.Join(src, "loose.txt"), []byte("again"), 0o644)
	m.ll.cursor = 1
	key(m, "r", " ", "c")
	if m.modal != conflictModal {
		t.Fatal("overwrite stayed enabled for the next haul")
	}
	key(m, "n")
	if read(t, root, "loose.txt") != "changed" || m.jobs[len(m.jobs)-1].state != refused {
		t.Fatal("a declined haul changed the target")
	}
}

func TestSessionSettingsChangeOnlyMemory(t *testing.T) {
	m, _, _ := start(t)
	key(m, "e")
	fields := config.Fields()
	for i, f := range fields {
		if f.Key == "streams" {
			m.pick = i
		}
	}
	key(m, "enter")
	m.input.SetValue("lots")
	key(m, "enter")
	if m.modal != editModal || m.notice == "" {
		t.Fatal("a bad value was accepted")
	}
	m.input.SetValue("7")
	key(m, "enter", "esc")
	if *m.settings.Streams != 7 || m.opt.Streams != 7 || m.modal != noModal || m.browser == nil {
		t.Fatalf("setting not applied: streams=%d opt=%d", *m.settings.Streams, m.opt.Streams)
	}
	if *m.deps.Settings.Streams != 2 {
		t.Fatal("the profile's own value was changed")
	}
}

func TestPasswordIsAskedOnceAndKeptForTheSession(t *testing.T) {
	root := t.TempDir()
	var got []string
	s := config.Settings{To: str("someone@host"), Root: &root, Hash: str("sha256")}
	m := New(Deps{Settings: s, StartDir: t.TempDir(),
		Dialer: func(_ config.Settings, pw func() (string, error)) (transport.Dialer, error) {
			p, _ := pw()
			got = append(got, p)
			return agent.Local{}, nil
		},
		Options: func(s config.Settings) (hauler.Options, error) {
			return hauler.Options{Root: *s.Root, Hash: *s.Hash}, nil
		}})
	t.Cleanup(m.closeBrowser)
	m.Update(tea.WindowSizeMsg{Width: 110, Height: 34})
	pump(m, m.Init())
	if m.modal != passwordModal {
		t.Fatal("no password prompt for an SSH target")
	}
	if strings.Contains(m.View(), "s3cret") {
		t.Fatal("unexpected")
	}
	m.input.SetValue("s3cret")
	if strings.Contains(m.View(), "s3cret") {
		t.Fatal("the password is shown on screen")
	}
	key(m, "enter")
	if m.browser == nil || len(got) != 1 || got[0] != "s3cret" {
		t.Fatalf("not connected with the typed password: %v %v", got, m.remoteErr)
	}
	pump(m, m.connect())
	if m.modal != noModal || len(got) != 2 || got[1] != "s3cret" {
		t.Fatal("the password was asked again within the session")
	}
}

func TestSmallTerminalAndMouse(t *testing.T) {
	m, _, _ := start(t)
	m.Update(tea.WindowSizeMsg{Width: 40, Height: 10})
	if !strings.Contains(m.View(), "at least") {
		t.Fatal("no notice on a tiny terminal")
	}
	m.Update(tea.WindowSizeMsg{Width: 110, Height: 34})
	for _, line := range strings.Split(m.View(), "\n") {
		if w := len([]rune(stripANSI(line))); w > 110 {
			t.Fatalf("a line is %d cells wide on a 110 column terminal: %q", w, line)
		}
	}
	m.Update(tea.MouseMsg{X: 80, Y: 3, Button: tea.MouseButtonLeft, Action: tea.MouseActionPress})
	if m.focus != remotePane {
		t.Fatal("a click on the right pane did not focus it")
	}
	m.Update(tea.MouseMsg{X: 5, Y: 5, Button: tea.MouseButtonLeft, Action: tea.MouseActionPress})
	if m.focus != localPane || m.ll.cursor != 2 {
		t.Fatalf("click did not pick the row: cursor=%d", m.ll.cursor)
	}
}

func stripANSI(s string) string {
	var b strings.Builder
	in := false
	for _, r := range s {
		switch {
		case r == 0x1b:
			in = true
		case in && (r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z'):
			in = false
		case !in:
			b.WriteRune(r)
		}
	}
	return b.String()
}

func TestConflictPromptWaitsForAnOpenDialogAndQueuedHaulKeepsItsTarget(t *testing.T) {
	m, src, root := start(t)
	m.ll.cursor = 1
	key(m, " ", "c")
	os.WriteFile(filepath.Join(src, "loose.txt"), []byte("changed"), 0o644)
	key(m, "?")
	j := &job{id: 99, state: running, dest: "", at: root, sources: []string{filepath.Join(src, "loose.txt")},
		dialer: m.dialer, opt: m.opt, settings: m.settings}
	m.jobs = append(m.jobs, j)
	m.Update(jobMsg{j, []any{jobDone{nil, &hauler.ConflictError{Paths: []string{"loose.txt (different content)"}}}}})
	if m.modal != helpModal {
		t.Fatal("the conflict prompt replaced a dialog the user had open")
	}
	key(m, "x")
	if m.modal != conflictModal || m.conflict != j {
		t.Fatal("the conflict prompt did not appear once the dialog closed")
	}
	// the haul was queued for this root; changing the session's root must not redirect it
	other := t.TempDir()
	m.settings.Root = &other
	key(m, "y")
	if read(t, root, "loose.txt") != "changed" {
		t.Fatal("the haul did not go where it was queued for")
	}
	if _, err := os.Stat(filepath.Join(other, "loose.txt")); err == nil {
		t.Fatal("the haul followed a later change of settings")
	}
}

func TestMissingDestinationFolderIsANewFolder(t *testing.T) {
	m, _, root := start(t)
	m.rel = "not/there/yet"
	pump(m, m.listRemote())
	if m.remoteErr != nil || !strings.Contains(m.View(), "new folder") {
		t.Fatalf("a destination that does not exist yet is shown as an error: %v", m.remoteErr)
	}
	m.ll.cursor = 1
	key(m, " ", "c")
	if read(t, root, "not", "there", "yet", "loose.txt") != "loose" {
		t.Fatal("the haul into the new folder did not land")
	}
}

func TestLogWrapsAndScrolls(t *testing.T) {
	m := New(Deps{StartDir: t.TempDir()})
	m.w, m.h = 80, 30
	long := "warning  " + strings.Repeat("x", 200) + " END"
	for i := 0; i < 20; i++ {
		m.say(fmt.Sprintf("line %d", i))
	}
	m.say(long)
	out := strings.Join(m.bottomLines(78), "\n")
	if !strings.Contains(out, "END") || strings.Count(out, "x") != 200 {
		t.Fatalf("long line is cut:\n%s", out)
	}
	if strings.Contains(out, "line 3") {
		t.Fatalf("old lines shown without scrolling:\n%s", out)
	}
	m.scrollLog(1000)
	out = strings.Join(m.bottomLines(78), "\n")
	if !strings.Contains(out, "line 0") || !strings.Contains(out, "newer lines below") {
		t.Fatalf("scrolled to the top, first line missing:\n%s", out)
	}
	m.scrollLog(-1000)
	if out = strings.Join(m.bottomLines(78), "\n"); !strings.Contains(out, "END") {
		t.Fatalf("back at the end:\n%s", out)
	}
}

func TestTallerLogOnATallTerminalAndTheMouseCanBeReleased(t *testing.T) {
	var kept []string
	m := New(Deps{StartDir: t.TempDir(), Log: func(l string) { kept = append(kept, l) }})
	m.w, m.h = 100, 40
	if short := (&Model{h: 24}).bottomH(); m.bottomH() <= short {
		t.Fatalf("log panel on 40 rows is %d high, on 24 rows %d", m.bottomH(), short)
	}
	m.say("one line")
	if len(kept) != 1 || kept[0] != "one line" {
		t.Fatalf("log lines handed on: %q", kept)
	}
	key(m, "m")
	if !m.mouseOff || !strings.Contains(m.footer(), "mouse released") {
		t.Fatal("m did not release the mouse")
	}
	if key(m, "m"); m.mouseOff {
		t.Fatal("m did not take the mouse back")
	}
}
