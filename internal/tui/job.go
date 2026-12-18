package tui

import (
	"context"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/snskArora/haulpass/internal/config"
	"github.com/snskArora/haulpass/internal/hauler"
	"github.com/snskArora/haulpass/internal/transport"
)

type jobState int

const (
	queued jobState = iota
	running
	finished
	failed
	conflicted
	refused
	cancelled
)

func (s jobState) String() string {
	return [...]string{"queued", "running", "done", "failed", "conflict", "skipped", "cancelled"}[s]
}

type flight struct {
	bytes, total uint64
	customs      bool
}

// job is one haul in the queue: its sources all land in one destination folder.
type job struct {
	id        int
	sources   []string
	dest      string
	overwrite bool
	state     jobState
	// where the haul goes is fixed when it is queued, so switching profile later cannot redirect it
	at       string
	dialer   transport.Dialer
	opt      hauler.Options
	settings config.Settings
	profile  string

	files, done, bad, skipped int
	total, sent               uint64
	per                       map[string]uint64
	flights                   map[string]*flight
	order                     []string
	stamped                   []string
	stampedBytes              uint64
	// comparing is the last report of the check before sending; empty once the plan is known
	comparing string
	// only limits a rerun to the files a conflict held back
	only       []string
	start, end time.Time
	res        *hauler.Result
	err        error
	cancel     context.CancelFunc
	ch         chan any
}

type jobDone struct {
	res *hauler.Result
	err error
}

type jobMsg struct {
	j     *job
	batch []any
}

func (j *job) reset() {
	j.files, j.done, j.bad, j.skipped, j.total, j.sent = 0, 0, 0, 0, 0, 0
	j.per, j.flights, j.order = map[string]uint64{}, map[string]*flight{}, nil
	j.res, j.err, j.stamped, j.stampedBytes, j.comparing = nil, nil, nil, 0, ""
}

func (j *job) launch() tea.Cmd {
	d, opt := j.dialer, j.opt
	j.reset()
	j.state, j.start = running, time.Now()
	ctx, cancel := context.WithCancel(context.Background())
	j.cancel = cancel
	j.ch = make(chan any, 512)
	opt.Dest, opt.Overwrite, opt.Only = j.dest, j.overwrite, j.only
	ch, sources := j.ch, j.sources
	go func() {
		res, err := hauler.Haul(ctx, d, opt, sources, func(e hauler.Event) { ch <- e })
		cancel()
		ch <- jobDone{res, err}
	}()
	return j.wait()
}

// wait hands the interface everything the haul reported since the last look, in one message.
func (j *job) wait() tea.Cmd {
	ch := j.ch
	return func() tea.Msg {
		batch := []any{<-ch}
		for len(batch) < 512 {
			if _, done := batch[len(batch)-1].(jobDone); done {
				break
			}
			select {
			case v := <-ch:
				batch = append(batch, v)
				continue
			default:
			}
			break
		}
		return jobMsg{j, batch}
	}
}

func (j *job) set(path string, n uint64) {
	j.sent += n - j.per[path]
	j.per[path] = n
}

func (j *job) land(path string) {
	if _, ok := j.flights[path]; !ok {
		return
	}
	delete(j.flights, path)
	for i, p := range j.order {
		if p == path {
			j.order = append(j.order[:i], j.order[i+1:]...)
			break
		}
	}
}

func (j *job) fly(path string, total uint64) *flight {
	f := j.flights[path]
	if f == nil {
		f = &flight{total: total}
		j.flights[path] = f
		j.order = append(j.order, path)
	}
	return f
}

// apply folds one engine event into the job and returns a log line when the event deserves one.
func (j *job) apply(e hauler.Event) string {
	switch e.Kind {
	case hauler.Comparing:
		j.comparing = e.Message
	case hauler.Planned:
		j.files++
		j.total += e.Total
	case hauler.Skipped:
		j.skipped++
	case hauler.Started:
		j.fly(e.Path, e.Total)
	case hauler.Hauling:
		j.set(e.Path, e.Bytes)
		f := j.fly(e.Path, e.Total)
		f.bytes, f.customs = e.Bytes, false
	case hauler.Customs:
		if f := j.flights[e.Path]; f != nil {
			f.customs = true
			if e.Total > 0 {
				f.bytes = e.Bytes
			}
		}
	case hauler.Stamped:
		j.done++
		j.stamped = append(j.stamped, e.Path)
		j.stampedBytes += e.Total
		j.set(e.Path, e.Bytes)
		j.land(e.Path)
	case hauler.Failed:
		j.bad++
		j.land(e.Path)
		return "failed  " + e.Path + "  " + e.Message
	case hauler.Note, hauler.Warning:
		line := string(e.Kind)
		if e.Path != "" {
			line += "  " + e.Path
		}
		return line + "  " + e.Message
	}
	return ""
}
