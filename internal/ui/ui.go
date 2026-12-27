// Package ui reports what downloads are doing: a live terminal view, plain
// lines, file paths only (--quiet), or JSON events (--json).
package ui

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"sort"
	"strings"
	"sync"
	"time"

	"golang.org/x/term"
)

// Event is one thing that happened to a download.
type Event struct {
	Kind        string // start, waiting, looking, info, progress, process, playlist, done, error, stopped
	Task        int
	URL         string
	Title       string
	Site        string
	Quality     string
	Ext         string
	Path        string
	Stage       string
	Error       string
	Note        string
	Thumbnail   string  // picture of the item, on info events
	Fraction    float64 // -1 when unknown
	Downloaded  int64
	Total       int64
	Speed       int64
	ETA         int
	Size        int64
	Seconds     float64
	Skipped     bool
	Live        bool
	LiveSeconds float64
	Playlist    string // the playlist an item belongs to, on its start event
	Index       int    // and its place in it
}

// Reporter receives events.
type Reporter interface{ Emit(Event) }

// ---- JSON ----------------------------------------------------------------------

// JSON writes one event per line.
type JSON struct {
	mu   sync.Mutex
	W    io.Writer
	last map[int]time.Time
}

func (j *JSON) Emit(e Event) {
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.last == nil {
		j.last = map[int]time.Time{}
	}
	var m map[string]any
	switch e.Kind {
	case "start":
		m = map[string]any{"event": "start", "url": e.URL}
	case "info":
		m = map[string]any{"event": "info", "title": e.Title, "site": e.Site, "quality": e.Quality, "ext": e.Ext, "path": e.Path}
		if e.Live {
			m["live"] = true
		}
		if e.Note != "" {
			m["note"] = e.Note
		}
	case "progress":
		if time.Since(j.last[e.Task]) < 500*time.Millisecond && e.Fraction < 1 {
			return
		}
		j.last[e.Task] = time.Now()
		m = map[string]any{"event": "progress", "downloaded": e.Downloaded, "speed": e.Speed}
		if e.Fraction >= 0 {
			m["fraction"] = round(e.Fraction, 3)
		}
		if e.Total > 0 {
			m["total"] = e.Total
			m["eta"] = e.ETA
		}
		if e.Live {
			m["live"] = true
			m["recorded"] = round(e.LiveSeconds, 1)
		}
	case "process":
		m = map[string]any{"event": "process", "stage": e.Stage}
	case "done":
		m = map[string]any{"event": "done", "path": e.Path, "size": e.Size, "seconds": round(e.Seconds, 1)}
		if e.Skipped {
			m["skipped"] = true
		}
	case "playlist":
		m = map[string]any{"event": "playlist", "url": e.URL, "title": e.Title, "items": e.Downloaded, "count": e.Total}
	case "error":
		m = map[string]any{"event": "error", "url": e.URL, "error": e.Error}
	case "stopped":
		m = map[string]any{"event": "stopped", "url": e.URL}
		if e.Path != "" {
			m["path"] = e.Path
		}
	default:
		return
	}
	if e.Task > 0 {
		m["task"] = e.Task
	}
	if e.URL != "" && m["url"] == nil && e.Kind != "progress" {
		m["url"] = e.URL
	}
	b, _ := json.Marshal(m)
	j.W.Write(append(b, '\n'))
}

func round(f float64, places int) float64 {
	p := 1.0
	for i := 0; i < places; i++ {
		p *= 10
	}
	return float64(int64(f*p+0.5)) / p
}

// ---- quiet ---------------------------------------------------------------------

// Quiet prints only file paths, one per line; failures go to stderr.
type Quiet struct {
	mu  sync.Mutex
	Out io.Writer
	Err io.Writer
}

func (q *Quiet) Emit(e Event) {
	q.mu.Lock()
	defer q.mu.Unlock()
	switch e.Kind {
	case "done":
		fmt.Fprintln(q.Out, e.Path)
	case "error":
		fmt.Fprintf(q.Err, "downit: %s: %s\n", firstNonEmpty(e.Title, e.URL), e.Error)
	}
}

// ---- plain ---------------------------------------------------------------------

// Plain prints a line when something starts and ends; for logs and pipes.
type Plain struct {
	mu  sync.Mutex
	Out io.Writer
	Err io.Writer
}

func (p *Plain) Emit(e Event) {
	p.mu.Lock()
	defer p.mu.Unlock()
	switch e.Kind {
	case "info":
		live := ""
		if e.Live {
			live = " (live: recording until Ctrl-C)"
		}
		fmt.Fprintf(p.Out, "Downloading %s · %s · %s%s\n", e.Title, e.Site, e.Quality, live)
		if e.Note != "" {
			fmt.Fprintf(p.Out, "  note: %s\n", e.Note)
		}
	case "process":
		fmt.Fprintf(p.Out, "  %s…\n", e.Stage)
	case "playlist":
		fmt.Fprintf(p.Out, "Playlist %s: %d of %d items\n", e.Title, e.Downloaded, e.Total)
	case "done":
		if e.Skipped {
			fmt.Fprintf(p.Out, "Already downloaded: %s\n", e.Path)
		} else {
			fmt.Fprintf(p.Out, "Saved %s (%s, %.1fs)\n", e.Path, Bytes(e.Size), e.Seconds)
		}
	case "error":
		fmt.Fprintf(p.Err, "Failed %s: %s\n", firstNonEmpty(e.Title, e.URL), e.Error)
	case "stopped":
		fmt.Fprintf(p.Err, "Stopped %s\n", firstNonEmpty(e.Title, e.URL))
	}
}

// ---- collector -------------------------------------------------------------------

// Collector keeps events for callers that report at the end (MCP).
type Collector struct {
	mu     sync.Mutex
	Events []Event
}

func (c *Collector) Emit(e Event) {
	if e.Kind == "progress" {
		return
	}
	c.mu.Lock()
	c.Events = append(c.Events, e)
	c.mu.Unlock()
}

// ---- terminal --------------------------------------------------------------------

type taskView struct {
	e     Event
	title string
	start time.Time
}

// TTY draws a live view of every running download.
type TTY struct {
	mu     sync.Mutex
	Out    *os.File
	Err    io.Writer
	color  bool
	tasks  map[int]*taskView
	drawn  int
	lastAt time.Time
	stop   chan struct{}
}

// NewTTY makes a terminal reporter writing to out.
func NewTTY(out *os.File, errw io.Writer) *TTY {
	t := &TTY{Out: out, Err: errw, tasks: map[int]*taskView{}, color: os.Getenv("NO_COLOR") == "" && os.Getenv("TERM") != "dumb", stop: make(chan struct{})}
	go func() { // keep spinners and live timers moving
		tk := time.NewTicker(250 * time.Millisecond)
		defer tk.Stop()
		for {
			select {
			case <-tk.C:
				t.mu.Lock()
				if len(t.tasks) > 0 {
					t.redraw()
				}
				t.mu.Unlock()
			case <-t.stop:
				return
			}
		}
	}()
	return t
}

// Close clears the live view.
func (t *TTY) Close() {
	t.mu.Lock()
	defer t.mu.Unlock()
	select {
	case <-t.stop:
	default:
		close(t.stop)
	}
	t.clear()
}

func (t *TTY) c(code, s string) string {
	if !t.color {
		return s
	}
	return "\x1b[" + code + "m" + s + "\x1b[0m"
}

func (t *TTY) width() int {
	if w, _, err := term.GetSize(int(t.Out.Fd())); err == nil && w > 20 {
		return w
	}
	return 80
}

func (t *TTY) clear() {
	if t.drawn > 0 {
		fmt.Fprintf(t.Out, "\x1b[%dF\x1b[J", t.drawn)
		t.drawn = 0
	}
}

// above prints lines above the live view.
func (t *TTY) above(w io.Writer, s string) {
	t.clear()
	fmt.Fprint(w, s)
	t.redraw()
}

func (t *TTY) Emit(e Event) {
	t.mu.Lock()
	defer t.mu.Unlock()
	tv := t.tasks[e.Task]
	switch e.Kind {
	case "start":
		t.tasks[e.Task] = &taskView{e: e, title: shortURL(e.URL), start: time.Now()}
		t.redraw()
	case "waiting", "looking":
		if tv != nil {
			tv.e.Kind = e.Kind
		}
	case "info":
		if tv == nil {
			tv = &taskView{start: time.Now()}
			t.tasks[e.Task] = tv
		}
		tv.title, tv.e.Kind = e.Title, e.Kind
		tv.e.Quality, tv.e.Site, tv.e.Live = e.Quality, e.Site, e.Live
		if e.Note != "" {
			t.above(t.Out, t.c("33", "! ")+e.Title+t.c("2", ": "+e.Note)+"\n")
		}
		t.redraw()
	case "progress", "process":
		if tv == nil {
			return
		}
		if e.Kind == "process" {
			tv.e.Stage = e.Stage
		} else {
			title, q, live := tv.e.Title, tv.e.Quality, tv.e.Live
			tv.e = e
			tv.e.Title, tv.e.Quality, tv.e.Live = title, q, live || e.Live
			tv.e.Stage = ""
		}
		if time.Since(t.lastAt) > 100*time.Millisecond {
			t.redraw()
		}
	case "done":
		delete(t.tasks, e.Task)
		title := firstNonEmpty(e.Title, titleOf(tv), e.Path)
		if e.Skipped {
			t.above(t.Out, t.c("2", "↷ Already downloaded: ")+title+"\n"+t.c("2", "  "+e.Path)+"\n")
			return
		}
		meta := []string{}
		if e.Quality != "" {
			meta = append(meta, e.Quality)
		}
		meta = append(meta, Bytes(e.Size), Duration(e.Seconds))
		t.above(t.Out, t.c("32", "✓ ")+title+"  "+t.c("2", strings.Join(meta, " · "))+"\n"+t.c("2", "  "+e.Path)+"\n")
	case "playlist":
		delete(t.tasks, e.Task)
		t.above(t.Out, t.c("36", "≡ ")+e.Title+t.c("2", fmt.Sprintf("  %d of %d items", e.Downloaded, e.Total))+"\n")
	case "error":
		delete(t.tasks, e.Task)
		t.above(t.Err, t.c("31", "✗ ")+firstNonEmpty(e.Title, titleOf(tv), e.URL)+t.c("31", ": "+e.Error)+"\n")
	case "stopped":
		delete(t.tasks, e.Task)
		msg := "stopped; run it again to resume"
		if e.Path != "" {
			msg = "recording saved: " + e.Path
		}
		t.above(t.Err, t.c("33", "■ ")+firstNonEmpty(e.Title, titleOf(tv), e.URL)+t.c("2", ": "+msg)+"\n")
	}
}

func titleOf(tv *taskView) string {
	if tv == nil {
		return ""
	}
	return tv.title
}

var spinner = []string{"⠋", "⠙", "⠹", "⠸", "⠼", "⠴", "⠦", "⠧", "⠇", "⠏"}

func (t *TTY) redraw() {
	t.clear()
	t.lastAt = time.Now()
	ids := make([]int, 0, len(t.tasks))
	for id := range t.tasks {
		ids = append(ids, id)
	}
	sort.Ints(ids)
	w := t.width() - 1
	const maxLines = 10
	var b strings.Builder
	lines := 0
	for i, id := range ids {
		if i == maxLines-1 && len(ids) > maxLines {
			fmt.Fprintf(&b, "%s\n", t.c("2", fmt.Sprintf("  … and %d more", len(ids)-i)))
			lines++
			break
		}
		b.WriteString(t.line(t.tasks[id], w))
		b.WriteByte('\n')
		lines++
	}
	fmt.Fprint(t.Out, b.String())
	t.drawn = lines
}

func (t *TTY) line(tv *taskView, w int) string {
	e := tv.e
	spin := spinner[int(time.Since(tv.start)/(100*time.Millisecond))%len(spinner)]
	var right string
	plainRight := 0
	switch {
	case e.Stage != "":
		s := spin + " " + e.Stage + "…"
		right, plainRight = t.c("36", s), Width(s)
	case e.Kind == "progress" && e.Live:
		dot := "●"
		if time.Now().Second()%2 == 1 {
			dot = " "
		}
		s := fmt.Sprintf("REC %s · %s · %s/s", clock(e.LiveSeconds), Bytes(e.Downloaded), Bytes(e.Speed))
		right, plainRight = t.c("31", dot)+" "+s, Width(dot)+1+Width(s)
	case e.Kind == "progress" && e.Fraction >= 0:
		const barW = 20
		filled := int(e.Fraction * barW)
		if filled > barW {
			filled = barW
		}
		bar := t.c("36", strings.Repeat("━", filled)) + t.c("2", strings.Repeat("─", barW-filled))
		s := fmt.Sprintf(" %3d%%  %s / %s  %s/s", int(e.Fraction*100), Bytes(e.Downloaded), Bytes(e.Total), Bytes(e.Speed))
		if e.ETA > 0 && e.Speed > 0 {
			s += "  " + Duration(float64(e.ETA)) + " left"
		}
		right, plainRight = bar+s, barW+Width(s)
	case e.Kind == "progress":
		s := fmt.Sprintf("%s %s  %s/s", spin, Bytes(e.Downloaded), Bytes(e.Speed))
		right, plainRight = s, Width(s)
	case e.Kind == "waiting":
		s := "Waiting…"
		right, plainRight = t.c("2", s), Width(s)
	default:
		s := spin + " Looking…"
		right, plainRight = t.c("2", s), Width(s)
	}
	title := tv.title
	if e.Quality != "" {
		title += " · " + e.Quality
	}
	room := w - plainRight - 2
	if room < 10 {
		room = 10
	}
	title = Truncate(title, room)
	pad := room - Width(title)
	if pad < 0 {
		pad = 0
	}
	return title + strings.Repeat(" ", pad+2) + right
}

// ---- formatting helpers ---------------------------------------------------------

// Bytes formats a size: 104.9 MB.
func Bytes(n int64) string {
	const unit = 1000
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	div, exp := int64(unit), 0
	for m := n / unit; m >= unit; m /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %cB", float64(n)/float64(div), "kMGTPE"[exp])
}

// Duration formats seconds compactly: 9s, 2m 05s, 1h 02m.
func Duration(s float64) string {
	switch {
	case s < 10:
		return fmt.Sprintf("%.1fs", s)
	case s < 60:
		return fmt.Sprintf("%ds", int(s))
	case s < 3600:
		return fmt.Sprintf("%dm %02ds", int(s)/60, int(s)%60)
	}
	return fmt.Sprintf("%dh %02dm", int(s)/3600, int(s)%3600/60)
}

func clock(s float64) string {
	n := int(s)
	if n >= 3600 {
		return fmt.Sprintf("%d:%02d:%02d", n/3600, n%3600/60, n%60)
	}
	return fmt.Sprintf("%02d:%02d", n/60, n%60)
}

// Clock formats seconds as 1:02:03 or 02:03.
func Clock(s float64) string { return clock(s) }

func shortURL(u string) string {
	u = strings.TrimPrefix(strings.TrimPrefix(u, "https://"), "http://")
	return strings.TrimPrefix(u, "www.")
}

func firstNonEmpty(v ...string) string {
	for _, s := range v {
		if s != "" {
			return s
		}
	}
	return ""
}

// Width is the number of terminal columns s takes.
func Width(s string) int {
	n := 0
	for _, r := range s {
		n += runeWidth(r)
	}
	return n
}

func runeWidth(r rune) int {
	switch {
	case r < 32 || (r >= 0x300 && r <= 0x36f) || r == 0x200b || r == 0xfe0f:
		return 0
	case r >= 0x1100 && (r <= 0x115f || r == 0x2329 || r == 0x232a ||
		(r >= 0x2e80 && r <= 0xa4cf && r != 0x303f) ||
		(r >= 0xac00 && r <= 0xd7a3) ||
		(r >= 0xf900 && r <= 0xfaff) ||
		(r >= 0xfe30 && r <= 0xfe6f) ||
		(r >= 0xff00 && r <= 0xff60) ||
		(r >= 0xffe0 && r <= 0xffe6) ||
		(r >= 0x1f300 && r <= 0x1f64f) ||
		(r >= 0x1f900 && r <= 0x1f9ff) ||
		(r >= 0x20000 && r <= 0x3fffd)):
		return 2
	}
	return 1
}

// Truncate cuts s to at most w columns, ending in … when cut.
func Truncate(s string, w int) string {
	if Width(s) <= w {
		return s
	}
	n := 0
	for i, r := range s {
		rw := runeWidth(r)
		if n+rw > w-1 {
			return s[:i] + "…"
		}
		n += rw
	}
	return s
}

// PadRight pads s with spaces to w columns.
func PadRight(s string, w int) string {
	if d := w - Width(s); d > 0 {
		return s + strings.Repeat(" ", d)
	}
	return s
}

// IsTerminal reports whether f is a terminal.
func IsTerminal(f *os.File) bool { return term.IsTerminal(int(f.Fd())) }
