package core

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"testing"
	"time"

	"downit/internal/config"
	"downit/internal/ui"
)

type recorder struct {
	mu     sync.Mutex
	events []ui.Event
	on     func(ui.Event)
}

func (r *recorder) Emit(e ui.Event) {
	r.mu.Lock()
	r.events = append(r.events, e)
	r.mu.Unlock()
	if r.on != nil {
		r.on(e)
	}
}

func (r *recorder) tasks(kind string) (out []int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, e := range r.events {
		if e.Kind == kind {
			out = append(out, e.Task)
		}
	}
	return
}

// A batch takes its turns in order, items in line say so, and one that is
// taken out of the line neither waits for it nor holds it up.
func TestBatchRunsInOrder(t *testing.T) {
	t.Setenv("DOWNIT_HOME", t.TempDir())
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(20 * time.Millisecond)
		w.Header().Set("Content-Type", "video/mp4")
		http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(make([]byte, 4096)))
	}))
	defer srv.Close()
	s := config.Defaults()
	s.Folder, s.Downloads, s.Metadata = t.TempDir(), 1, false
	rec := &recorder{}
	r, err := New(&s, Options{}, rec)
	if err != nil {
		t.Fatal(err)
	}
	rec.on = func(e ui.Event) {
		if e.Kind == "start" && e.Task == 4 && !r.CancelTask(4) {
			t.Error("an item that is announced can't be canceled")
		}
	}
	var ts []Target
	for i := range 6 {
		ts = append(ts, Target{URL: srv.URL + "/clip" + string(rune('a'+i)) + ".mp4", Playlist: "Series", Index: i + 1})
	}
	res := r.RunTargets(context.Background(), ts)
	if got := rec.tasks("start"); !slices.Equal(got, []int{1, 2, 3, 4, 5, 6}) {
		t.Errorf("started %v", got)
	}
	if got := rec.tasks("looking"); !slices.Equal(got, []int{1, 2, 3, 5, 6}) {
		t.Errorf("ran %v; errors %v", got, rec.tasks("error"))
	}
	if got := rec.tasks("done"); len(got) != 5 {
		t.Errorf("done %v of %+v", got, res)
	}
	if !slices.Contains(rec.tasks("waiting"), 6) {
		t.Error("the last item never said it waits")
	}
	if got := rec.tasks("stopped"); !slices.Equal(got, []int{4}) {
		t.Errorf("stopped %v", got)
	}
	// It leaves the line at once, not when its turn comes: that is when the
	// second item is done and the third takes the slot.
	at := func(kind string, task int) int {
		return slices.IndexFunc(rec.events, func(e ui.Event) bool { return e.Kind == kind && e.Task == task })
	}
	if stop, turn := at("stopped", 4), at("done", 2); stop < 0 || stop > turn {
		t.Errorf("stopped at event %d, after its turn came at %d", stop, turn)
	}
}

func TestSponsorsKeepBeatsSettings(t *testing.T) {
	t.Setenv("DOWNIT_HOME", t.TempDir())
	s := config.Defaults()
	s.Sponsors = "remove"
	for keep, want := range map[bool]string{true: "", false: "remove"} {
		r, err := New(&s, Options{SponsorsKeep: keep}, &recorder{})
		if err != nil {
			t.Fatal(err)
		}
		if r.sponsorMode != want {
			t.Errorf("keep %v: mode %q", keep, r.sponsorMode)
		}
	}
}
