package tui

import (
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"github.com/charmbracelet/lipgloss"

	"github.com/snskArora/haulpass/internal/config"
	"github.com/snskArora/haulpass/internal/hauler"
)

var (
	accent   = lipgloss.Color("6")
	dim      = lipgloss.NewStyle().Faint(true)
	bold     = lipgloss.NewStyle().Bold(true)
	cursorOn = lipgloss.NewStyle().Reverse(true)
	picked   = lipgloss.NewStyle().Foreground(lipgloss.Color("3"))
	bad      = lipgloss.NewStyle().Foreground(lipgloss.Color("1"))
	good     = lipgloss.NewStyle().Foreground(lipgloss.Color("2"))
)

// bottomH is the height of the bottom panel: taller when the terminal has the rows for it.
func (m *Model) bottomH() int {
	if m.h >= 34 {
		return 14
	}
	return 10
}

type geometry struct {
	paneTop, paneH, leftW, rightW, rows int
}

func (m *Model) geometry() geometry {
	g := geometry{paneTop: 1}
	g.paneH = max(m.h-1-1-m.bottomH(), 5)
	g.leftW = m.w / 2
	g.rightW = m.w - g.leftW
	g.rows = max(g.paneH-3, 1)
	return g
}

func (m *Model) rows() int { return m.geometry().rows }

func box(w, h int, focused bool, lines []string) string {
	st := lipgloss.NewStyle().Border(lipgloss.RoundedBorder()).Width(w - 2).Height(h - 2)
	if focused {
		st = st.BorderForeground(accent)
	}
	if len(lines) > h-2 {
		lines = lines[:h-2]
	}
	return st.Render(strings.Join(lines, "\n"))
}

func (m *Model) View() string {
	if m.w < 60 || m.h < 20 {
		return "haulpass needs a terminal of at least 60 x 20"
	}
	if m.modal != noModal {
		return lipgloss.Place(m.w, m.h, lipgloss.Center, lipgloss.Center, m.modalView())
	}
	g := m.geometry()
	panes := lipgloss.JoinHorizontal(lipgloss.Top,
		box(g.leftW, g.paneH, m.focus == localPane, m.localLines(g.leftW-2, g.rows)),
		box(g.rightW, g.paneH, m.focus == remotePane, m.remoteLines(g.rightW-2, g.rows)))
	return strings.Join([]string{m.header(), panes, box(m.w, m.bottomH(), false, m.bottomLines(m.w-2)), m.footer()}, "\n")
}

func (m *Model) header() string {
	s := " haulpass"
	if m.profile != "" {
		s += "  profile: " + m.profile
	}
	if t := m.target(); t != "" && m.settings.Root != nil {
		s += "  ->  " + t + ":" + *m.settings.Root
	}
	if m.settings.Hash != nil {
		s += "  " + *m.settings.Hash
	}
	return bold.Render(fit(s, m.w))
}

func (m *Model) footer() string {
	if m.notice != "" {
		return bad.Render(fit(" "+m.notice, m.w))
	}
	if m.mouseOff {
		return picked.Render(fit(" mouse released: drag to select text, copy it as in any terminal; m gives the mouse back to haulpass", m.w))
	}
	return dim.Render(fit(" tab pane  space select  c haul  n new folder  p profiles  e settings  x cancel  [ ] log  m copy  ? help  q quit", m.w))
}

func (m *Model) localLines(w, rows int) []string {
	title := "Local  " + tailFit(m.dir, max(w-24, 10))
	if n := len(m.selected); n > 0 {
		title += fmt.Sprintf("  (%d selected)", n)
	}
	lines := []string{bold.Render(fit(title, w))}
	if m.localErr != nil {
		return append(lines, bad.Render(fit(m.localErr.Error(), w)))
	}
	if len(m.local) == 0 {
		return append(lines, dim.Render(fit("(empty)", w)))
	}
	for i := m.ll.top; i < len(m.local) && i < m.ll.top+rows; i++ {
		e := m.local[i]
		mark, name, size := "  ", e.name, human(e.size)
		sel := m.selected[filepath.Join(m.dir, e.name)]
		if sel {
			mark = "* "
		}
		if e.dir {
			name, size = name+"/", ""
		}
		line := fit(mark+name, w-10) + fit(strings.Repeat(" ", max(10-len(size), 0))+size, 10)
		switch {
		case i == m.ll.cursor && m.focus == localPane:
			line = cursorOn.Render(line)
		case sel:
			line = picked.Render(line)
		}
		lines = append(lines, line)
	}
	return lines
}

func (m *Model) remoteLines(w, rows int) []string {
	at := m.where(m.rel)
	if t := m.target(); t != "" && t != "local" {
		at = t + ":" + at
	}
	lines := []string{bold.Render(fit("Target  "+tailFit(at, max(w-10, 10)), w))}
	switch {
	case m.remoteErr != nil:
		for _, part := range strings.Split(m.remoteErr.Error(), "\n") {
			lines = append(lines, bad.Render(fit(part, w)))
		}
		return lines
	case m.loading:
		return append(lines, dim.Render(fit("reading...", w)))
	case m.isFresh(m.rel):
		return append(lines, dim.Render(fit("(new folder, created by the first haul into it)", w)))
	case len(m.remote) == 0:
		return append(lines, dim.Render(fit("(empty)", w)))
	}
	for i := m.rl.top; i < len(m.remote) && i < m.rl.top+rows; i++ {
		e := m.remote[i]
		mark, name, size := "  ", e.Name, human(e.Size)
		switch {
		case e.Dir:
			name, size = name+"/", ""
		case e.Stamped:
			mark = "+ "
		default:
			mark = "? "
		}
		line := fit(mark+name, w-10) + fit(strings.Repeat(" ", max(10-len(size), 0))+size, 10)
		if i == m.rl.cursor && m.focus == remotePane {
			line = cursorOn.Render(line)
		}
		lines = append(lines, line)
	}
	return lines
}

func (m *Model) bottomLines(w int) []string {
	var lines []string
	waiting := 0
	for _, j := range m.jobs {
		if j.state == queued {
			waiting++
		}
	}
	j := m.active()
	if j == nil {
		status := "No haul running."
		if waiting > 0 {
			status = fmt.Sprintf("%d haul(s) waiting.", waiting)
		}
		lines = append(lines, dim.Render(fit(status+"  Select on the left, open the destination on the right, press c.", w)))
	} else {
		sent := min(j.sent, j.total)
		frac := 1.0
		if j.total > 0 {
			frac = float64(sent) / float64(j.total)
		}
		tail := fmt.Sprintf(" %3.0f%%  (%d/%d files) (%s)", frac*100, j.done, j.files, pair(sent, j.total))
		if secs := time.Since(j.start).Seconds(); secs >= 1 && sent > 0 {
			rate := float64(sent) / secs
			tail += fmt.Sprintf("  %s/s", human(uint64(rate)))
			if sent < j.total {
				tail += "  ETA " + clock(time.Duration(float64(j.total-sent)/rate*float64(time.Second)))
			}
		}
		head := fmt.Sprintf("haul %d -> %s ", j.id, tailFit(j.at, 32))
		if waiting > 0 {
			tail += fmt.Sprintf("  +%d waiting", waiting)
		}
		if j.files == 0 {
			// nothing is planned yet: the sources are being read and compared with what the target lists
			tail, frac = "  preparing", 0
			if j.comparing != "" {
				tail = "  comparing with the target  " + j.comparing
			}
			if waiting > 0 {
				tail += fmt.Sprintf("  +%d waiting", waiting)
			}
		}
		lines = append(lines, fit(head+bar(frac, max(min(w-len(head)-len(tail)-2, 40), 0))+tail, w))
		if j.files > 0 && j.comparing != "" {
			lines = append(lines, dim.Render(fit("  comparing with the target  "+j.comparing, w)))
		}
		for i, p := range j.order {
			if i == 3 {
				lines = append(lines, dim.Render(fit(fmt.Sprintf("  and %d more in flight", len(j.order)-3), w)))
				break
			}
			f := j.flights[p]
			phase, frac := "hauling", 0.0
			if f.customs {
				phase = "customs"
			}
			if f.total > 0 {
				frac = float64(f.bytes) / float64(f.total)
			}
			lines = append(lines, fit(fmt.Sprintf("  %s %s %3.0f%%  %s", phase, bar(frac, 12), min(frac, 1)*100, tailFit(p, max(w-36, 10))), w))
		}
	}
	room := m.bottomH() - 2 - len(lines)
	var wrapped []string
	for _, l := range m.log {
		st := dim
		switch {
		case strings.HasPrefix(l, "failed") || strings.Contains(l, " failed:"):
			st = bad
		case strings.Contains(l, " done:"):
			st = good
		}
		for _, part := range wrap(l, w) {
			wrapped = append(wrapped, st.Render(part))
		}
	}
	if len(wrapped) <= room {
		m.logOff = 0
	}
	m.logOff = min(m.logOff, max(len(wrapped)-room+1, 0))
	if m.logOff > 0 && room > 1 {
		room--
		end := len(wrapped) - m.logOff
		lines = append(lines, wrapped[max(end-room, 0):end]...)
		return append(lines, picked.Render(fit(fmt.Sprintf("  %d newer lines below: ] or wheel down", m.logOff), w)))
	}
	return append(lines, wrapped[max(len(wrapped)-room, 0):]...)
}

func (m *Model) modalView() string {
	w := min(m.w-4, 76)
	var lines []string
	add := func(s ...string) { lines = append(lines, s...) }
	switch m.modal {
	case passwordModal:
		add(bold.Render("Password for "+m.target()), "", m.input.View(), "",
			dim.Render("Kept in memory until haulpass exits. Never written anywhere."), dim.Render("enter connect   esc cancel"))
	case folderModal:
		add(bold.Render("New folder in "+m.where(m.rel)), "", m.input.View(), "",
			dim.Render("It is created on the target by the first haul into it."), dim.Render("enter open   esc cancel"))
	case conflictModal:
		j := m.conflict
		add(bold.Render(fmt.Sprintf("Haul %d: held back, the target already has these with other content", j.id)), "")
		var ce *hauler.ConflictError
		if errors.As(j.err, &ce) {
			for i, p := range ce.Paths {
				if i == 8 {
					add(dim.Render(fmt.Sprintf("  and %d more", len(ce.Paths)-8)))
					break
				}
				add(fit("  "+p, w-4))
			}
		}
		add("", "Replace them for this one haul? Old copies go to the trash on the target.", "", dim.Render("y replace   n leave them"))
	case profileModal:
		add(bold.Render("Profiles"), "")
		for i, name := range m.profiles() {
			line := "  " + name
			if name == m.profile {
				line += "  (in use)"
			}
			if i == m.pick {
				line = cursorOn.Render(fit(line, w-4))
			}
			add(line)
		}
		add("", dim.Render("enter use   esc close"))
	case settingsModal, editModal:
		add(bold.Render("Settings for this session"), dim.Render("Changes last until haulpass exits. The config file is not touched."), "")
		fields := config.Fields()
		rows := max(m.h-12, 5)
		top := min(max(m.pick-rows+1, 0), max(len(fields)-rows, 0))
		for i := top; i < len(fields) && i < top+rows; i++ {
			v, set := fields[i].Get(m.settings)
			if !set {
				v = "(default)"
			}
			line := fit(fields[i].Key, 16) + " " + fit(v, w-22)
			if i == m.pick {
				line = cursorOn.Render(line)
			}
			add(line)
		}
		if m.modal == editModal {
			add("", fit(fields[m.pick].Question, w-4), m.input.View(), dim.Render("enter set   empty clears   esc back"))
		} else {
			add("", dim.Render("enter edit   esc close"))
		}
	case quitModal:
		add(bold.Render("A haul is running"), "", "Quit and stop it? What reached the target is kept and the next run resumes.", "", dim.Render("y quit   any other key stay"))
	case helpModal:
		add(bold.Render("Keys"), "",
			"tab             switch between local and target",
			"up down j k     move          pgup pgdn home end",
			"enter right l   open folder   backspace left h   go up",
			"space           select or unselect (local)",
			"a               select all or none in this folder",
			"esc             clear the selection",
			".               show or hide dot files",
			"c or F5         haul the selection into the open target folder",
			"n               name a new folder on the target",
			"x               cancel the running haul",
			"p               switch profile      e   session settings",
			"r               reread both panes",
			"[ ]             scroll the log back and forward (or the mouse wheel over it)",
			"m               release the mouse to select and copy text; m again takes it back",
			"q               quit", "",
			"Target marks:  + stamped in the ledger   ? on the target but not in the ledger", "",
			"Everything selected travels as one haul; a folder keeps its name on the target.",
			"Hauls run one after another.", "", dim.Render("any key closes"))
	}
	if m.notice != "" && m.modal != helpModal {
		add("", bad.Render(fit(m.notice, w-4)))
	}
	return lipgloss.NewStyle().Border(lipgloss.RoundedBorder()).BorderForeground(accent).Padding(1, 2).Width(w).Render(strings.Join(lines, "\n"))
}
