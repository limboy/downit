package cli

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"

	"downit/internal/config"
	"downit/internal/core"
	"downit/internal/extract"
	"downit/internal/ff"
	"downit/internal/media"
	"downit/internal/netx"
	"downit/internal/store"
	"downit/internal/ui"
)

var color = os.Getenv("NO_COLOR") == "" && ui.IsTerminal(os.Stdout)

func dim(s string) string {
	if !color {
		return s
	}
	return "\x1b[2m" + s + "\x1b[0m"
}

func bold(s string) string {
	if !color {
		return s
	}
	return "\x1b[1m" + s + "\x1b[0m"
}

func green(s string) string {
	if !color {
		return s
	}
	return "\x1b[32m" + s + "\x1b[0m"
}

func red(s string) string {
	if !color {
		return s
	}
	return "\x1b[31m" + s + "\x1b[0m"
}

// table prints rows with columns padded to fit.
func table(header []string, rows [][]string) {
	w := make([]int, len(header))
	for i, h := range header {
		w[i] = ui.Width(h)
	}
	for _, r := range rows {
		for i, c := range r {
			if cw := ui.Width(c); i < len(w) && cw > w[i] {
				w[i] = cw
			}
		}
	}
	line := func(r []string, style func(string) string) {
		var b strings.Builder
		for i, c := range r {
			if i == len(r)-1 {
				b.WriteString(c)
			} else {
				b.WriteString(ui.PadRight(c, w[i]) + "  ")
			}
		}
		fmt.Println(style(strings.TrimRight(b.String(), " ")))
	}
	line(header, bold)
	for _, r := range rows {
		line(r, func(s string) string { return s })
	}
}

// extractFlags are the flags info and formats share.
func extractFlags(f *flags) func() (core.Options, error) {
	cookies := f.str("", "cookies", "FILE", "use a Netscape cookie file")
	noCookies := f.boolean("", "no-cookies", "use no cookies at all")
	proxy := f.str("", "proxy", "URL", "proxy, e.g. socks5://127.0.0.1:1080")
	headers := f.strSlice("H", "header", "K:V", "add an HTTP header (repeatable)")
	referer := f.str("", "referer", "URL", "send this Referer HTTP header")
	return func() (core.Options, error) {
		hdrs, err := parseHeaders(*headers, *referer)
		if err != nil {
			return core.Options{}, usageErr("%v", err)
		}
		return core.Options{CookieFile: *cookies, NoCookies: *noCookies, Proxy: *proxy, Headers: hdrs}, nil
	}
}

func lookup(ctx context.Context, o core.Options, u string) (*media.Media, error) {
	s, err := config.Load()
	if err != nil {
		return nil, err
	}
	r, err := core.New(s, o, &ui.Collector{})
	if err != nil {
		return nil, err
	}
	if !strings.Contains(u, "://") {
		return nil, usageErr("%q is not a link", u)
	}
	return extract.Extract(ctx, r.X, u)
}

// ---- info -------------------------------------------------------------------------

func cmdInfo(ctx context.Context, args []string) error {
	f := newFlags()
	opts := extractFlags(f)
	jsonOut := f.boolean("", "json", "print JSON")
	if err := helpOr(f, args, "Usage: downit info <url>\n\nShows a link's title, formats and playlist items.\n"); err != nil {
		return err
	}
	if len(f.args) != 1 {
		return usageErr("give one link: downit info <url>")
	}
	o, err := opts()
	if err != nil {
		return err
	}
	m, err := lookup(ctx, o, f.args[0])
	if err != nil {
		return err
	}
	if *jsonOut {
		return printJSON(m)
	}
	row := func(k, v string) {
		if v != "" {
			fmt.Printf("%s  %s\n", dim(ui.PadRight(k, 10)), v)
		}
	}
	row("Title", bold(m.Title))
	row("Site", m.Site)
	row("Author", m.Author)
	if !m.Date.IsZero() {
		row("Published", m.Date.Format("2006-01-02"))
	}
	if m.Duration > 0 {
		row("Duration", ui.Clock(m.Duration))
	}
	if m.IsLive {
		row("Live", red("● live now")+dim(" — downit get records until Ctrl-C"))
	}
	row("Link", m.URL)
	if m.IsPlaylist {
		row("Items", strconv.Itoa(len(m.Entries)))
		fmt.Println()
		wn := len(strconv.Itoa(len(m.Entries)))
		for i, e := range m.Entries {
			d := ""
			if e.Duration > 0 {
				d = dim("  " + ui.Clock(e.Duration))
			}
			fmt.Printf("  %*d. %s%s\n", wn, i+1, ui.Truncate(firstOf(e.Title, e.URL), 90), d)
		}
		fmt.Println(dim("\nPick items with: downit get --items 1,3,5-7 " + m.URL))
		return nil
	}
	row("Qualities", qualities(m))
	var subs, auto []string
	for _, s := range m.Subtitles {
		if s.Auto {
			auto = append(auto, s.Lang)
		} else {
			subs = append(subs, s.Lang)
		}
	}
	row("Subtitles", strings.Join(subs, ", "))
	if len(auto) > 0 {
		shown := auto
		if len(shown) > 8 {
			shown = append(append([]string{}, shown[:8]...), fmt.Sprintf("+%d more", len(auto)-8))
		}
		row("Captions", strings.Join(shown, ", ")+dim(" (automatic)"))
	}
	row("Formats", fmt.Sprintf("%d — see downit formats %s", len(m.Formats), m.URL))
	return nil
}

func firstOf(v ...string) string {
	for _, s := range v {
		if s != "" {
			return s
		}
	}
	return ""
}

func qualities(m *media.Media) string {
	seen := map[int]int64{}
	audio := false
	for _, f := range m.Formats {
		if !f.HasVideo() {
			audio = true
			continue
		}
		if f.Height > 0 && f.Size > seen[f.Height] {
			seen[f.Height] = f.Size
		} else if _, ok := seen[f.Height]; !ok {
			seen[f.Height] = f.Size
		}
	}
	hs := make([]int, 0, len(seen))
	for h := range seen {
		hs = append(hs, h)
	}
	sort.Sort(sort.Reverse(sort.IntSlice(hs)))
	var out []string
	for _, h := range hs {
		label := "video"
		if h > 0 {
			label = fmt.Sprintf("%dp", h)
		}
		out = append(out, label)
	}
	if audio {
		out = append(out, "audio")
	}
	return strings.Join(out, ", ")
}

// ---- formats ------------------------------------------------------------------------

func cmdFormats(ctx context.Context, args []string) error {
	f := newFlags()
	opts := extractFlags(f)
	jsonOut := f.boolean("", "json", "print JSON")
	if err := helpOr(f, args, "Usage: downit formats <url>\n\nLists the formats a link offers, to choose with downit get -f.\n"); err != nil {
		return err
	}
	if len(f.args) != 1 {
		return usageErr("give one link: downit formats <url>")
	}
	o, err := opts()
	if err != nil {
		return err
	}
	m, err := lookup(ctx, o, f.args[0])
	if err != nil {
		return err
	}
	if m.IsPlaylist {
		return fmt.Errorf("this is a playlist of %d items; run downit formats on one of them", len(m.Entries))
	}
	if *jsonOut {
		return printJSON(m.Formats)
	}
	fs := append([]media.Format{}, m.Formats...)
	sort.SliceStable(fs, func(i, j int) bool {
		a, b := fs[i], fs[j]
		if a.HasVideo() != b.HasVideo() {
			return !a.HasVideo()
		}
		if a.Height != b.Height {
			return a.Height < b.Height
		}
		return a.TBR < b.TBR
	})
	var rows [][]string
	for _, x := range fs {
		fps := ""
		if x.FPS > 0 {
			fps = strconv.Itoa(int(x.FPS + 0.5))
		}
		vc, ac := codec(x.VCodec), codec(x.ACodec)
		size := ""
		if x.Size > 0 {
			size = ui.Bytes(x.Size)
		}
		tbr := ""
		if x.TBR > 0 {
			tbr = fmt.Sprintf("%dk", int(x.TBR+0.5))
		}
		proto := x.Protocol
		note := strings.TrimSpace(strings.Join([]string{x.Lang, x.Note}, " "))
		rows = append(rows, []string{x.ID, x.Ext, x.Resolution(), fps, vc, ac, size, tbr, proto, note})
	}
	table([]string{"ID", "EXT", "RESOLUTION", "FPS", "VIDEO", "AUDIO", "SIZE", "BITRATE", "PROTO", "NOTE"}, rows)
	fmt.Println(dim("\nChoose with: downit get -f <id> or -f <video>+<audio> " + m.URL))
	return nil
}

func codec(c string) string {
	switch c {
	case "none":
		return "—"
	case "":
		return "?"
	}
	if i := strings.IndexByte(c, '.'); i > 0 {
		return c[:i]
	}
	return c
}

// ---- list ------------------------------------------------------------------------------

func cmdList(args []string) error {
	f := newFlags()
	n := f.str("n", "limit", "N", "show the last N downloads (default 20)")
	all := f.boolean("", "all", "show every download")
	failed := f.boolean("", "failed", "show only downloads that failed")
	clear := f.boolean("", "clear", "remove downloads from the list; files stay")
	jsonOut := f.boolean("", "json", "print JSON")
	if err := helpOr(f, args, "Usage: downit list\n\nDownloads made from the command line, subscriptions and AI agents.\n"); err != nil {
		return err
	}
	if *clear {
		k, err := store.ClearDownloads(*failed)
		if err == nil {
			fmt.Printf("Removed %d from the list; files stay.\n", k)
		}
		return err
	}
	ds, err := store.Downloads()
	if err != nil {
		return err
	}
	if *failed {
		var keep []store.Download
		for _, d := range ds {
			if d.Status == "failed" {
				keep = append(keep, d)
			}
		}
		ds = keep
	}
	limit := 20
	if *n != "" {
		if limit, err = strconv.Atoi(*n); err != nil || limit < 1 {
			return usageErr("-n takes a number")
		}
	}
	if !*all && len(ds) > limit {
		ds = ds[len(ds)-limit:]
	}
	if *jsonOut {
		if ds == nil {
			ds = []store.Download{}
		}
		return printJSON(ds)
	}
	if len(ds) == 0 {
		fmt.Println("No downloads yet. Try: downit get <url>")
		return nil
	}
	var rows [][]string
	for _, d := range ds {
		st := green("✓")
		where := d.Path
		if d.Status == "failed" {
			st, where = red("✗"), d.Error
		} else if _, err := os.Stat(d.Path); err != nil {
			st, where = dim("?"), d.Path+dim(" (moved or deleted)")
		}
		size := ""
		if d.Size > 0 {
			size = ui.Bytes(d.Size)
		}
		rows = append(rows, []string{st, d.Time.Local().Format("Jan 02 15:04"), ui.Truncate(firstOf(d.Title, d.URL), 48), d.Site, d.Quality, size, where})
	}
	table([]string{" ", "WHEN", "TITLE", "SITE", "QUALITY", "SIZE", "FILE"}, rows)
	return nil
}

// ---- settings ----------------------------------------------------------------------------

func cmdSettings(args []string) error {
	f := newFlags()
	jsonOut := f.boolean("", "json", "print JSON")
	help := `Usage:
  downit settings                  list settings
  downit settings <key>            show one
  downit settings <key> <value>    change one, e.g. downit settings quality 1080
  downit settings reset [key]      back to the default

Settings are kept in ` + config.Dir() + "\n"
	if err := helpOr(f, args, help); err != nil {
		return err
	}
	s, err := config.Load()
	if err != nil {
		return err
	}
	a := f.args
	switch {
	case len(a) == 0:
		if *jsonOut {
			return printJSON(s)
		}
		keys := s.Keys()
		w := 0
		for _, k := range keys {
			if len(k.Name) > w {
				w = len(k.Name)
			}
		}
		for _, k := range keys {
			v := k.Value
			if v == "" {
				v = dim("—")
			}
			extra := ""
			if len(k.Values) > 0 && k.Kind.String() != "bool" {
				extra = " (" + strings.Join(k.Values, ", ") + ")"
			}
			fmt.Printf("%s  %s\n%s  %s\n", bold(ui.PadRight(k.Name, w)), v, strings.Repeat(" ", w), dim(k.Desc+extra))
		}
		return nil
	case a[0] == "reset":
		name := ""
		if len(a) > 1 {
			name = a[1]
		}
		if err := s.Reset(name); err != nil {
			return usageErr("%v", err)
		}
		if err := s.Save(); err != nil {
			return err
		}
		if name == "" {
			fmt.Println("All settings are back to their defaults.")
		} else {
			v, _ := s.Get(name)
			fmt.Printf("%s = %s\n", name, v)
		}
		return nil
	case len(a) == 1:
		v, err := s.Get(a[0])
		if err != nil {
			return usageErr("%v", err)
		}
		if *jsonOut {
			return printJSON(map[string]string{a[0]: v})
		}
		fmt.Println(v)
		return nil
	default:
		if err := s.Set(a[0], strings.Join(a[1:], " ")); err != nil {
			return usageErr("%v", err)
		}
		if err := s.Save(); err != nil {
			return err
		}
		v, _ := s.Get(a[0])
		fmt.Printf("%s = %s\n", a[0], v)
		return nil
	}
}

// ---- sites ---------------------------------------------------------------------------------

func cmdSites(args []string) error {
	f := newFlags()
	jsonOut := f.boolean("", "json", "print JSON")
	if err := helpOr(f, args, "Usage: downit sites\n\nSites with their own extractors.\n"); err != nil {
		return err
	}
	type row struct {
		Site  string `json:"site"`
		Reads string `json:"reads"`
	}
	var rows []row
	for _, x := range extract.Sites {
		rows = append(rows, row{x.Name, x.Reads})
	}
	rows = append(rows,
		row{"Direct links", "links to media files and HLS playlists (.m3u8), live included"},
		row{"Any page", "pages that show their video plainly"})
	if *jsonOut {
		return printJSON(rows)
	}
	w := 0
	for _, r := range rows {
		if n := ui.Width(r.Site); n > w {
			w = n
		}
	}
	for _, r := range rows {
		fmt.Printf("%s  %s\n", ui.PadRight(r.Site, w), dim(r.Reads))
	}
	fmt.Println(dim("\nDRM-protected media (Netflix, Disney+, Spotify and the like) can't be downloaded."))
	return nil
}

// ---- ffmpeg ------------------------------------------------------------------------------------

func cmdFFmpeg(ctx context.Context, args []string) error {
	f := newFlags()
	jsonOut := f.boolean("", "json", "print JSON")
	help := `Usage:
  downit ffmpeg             which FFmpeg is used
  downit ffmpeg install     download FFmpeg into Downit's folder
  downit ffmpeg remove      remove Downit's FFmpeg

FFmpeg joins separate video and sound, converts (--to), cuts (--section),
removes sponsors and writes metadata. Without it Downit saves what sites send.
`
	if err := helpOr(f, args, help); err != nil {
		return err
	}
	sub := ""
	if len(f.args) > 0 {
		sub = f.args[0]
	}
	switch sub {
	case "", "status":
		p := ff.Path()
		if *jsonOut {
			return printJSON(map[string]any{"path": p, "version": verOf(p), "own": p != "" && p == ff.Installed()})
		}
		if p == "" {
			fmt.Println("No FFmpeg. Run: downit ffmpeg install")
			return nil
		}
		whose := "from your system"
		if p == ff.Installed() {
			whose = "Downit's own"
		}
		fmt.Printf("FFmpeg %s\n%s\n", verOf(p), dim(p+" ("+whose+")"))
		return nil
	case "install":
		s, _ := config.Load()
		proxy := ""
		if s != nil {
			proxy = s.Proxy
		}
		c, err := netx.NewClient(netx.Options{Proxy: proxy})
		if err != nil {
			return err
		}
		return installFFmpeg(ctx, c, *jsonOut)
	case "remove", "uninstall":
		had, err := ff.Remove()
		if err != nil {
			return err
		}
		if *jsonOut {
			return printJSON(map[string]bool{"removed": had})
		}
		if had {
			fmt.Println("Removed Downit's FFmpeg.")
		} else {
			fmt.Println("Downit has no FFmpeg of its own to remove.")
		}
		if p := ff.Path(); p != "" {
			fmt.Println(dim("Your system's FFmpeg is still used: " + p))
		}
		return nil
	}
	return usageErr("unknown ffmpeg command %q: use install or remove", sub)
}

func verOf(p string) string {
	if p == "" {
		return ""
	}
	return ff.Version(p)
}

func installFFmpeg(ctx context.Context, c *http.Client, jsonOut bool) error {
	tty := !jsonOut && ui.IsTerminal(os.Stdout)
	last := time.Time{}
	progress := func(done, total int64) {
		if !tty || time.Since(last) < 100*time.Millisecond {
			return
		}
		last = time.Now()
		if total > 0 {
			fmt.Printf("\r\x1b[KDownloading FFmpeg… %d%%  %s / %s", done*100/total, ui.Bytes(done), ui.Bytes(total))
		} else {
			fmt.Printf("\r\x1b[KDownloading FFmpeg… %s", ui.Bytes(done))
		}
	}
	if !tty && !jsonOut {
		fmt.Println("Downloading FFmpeg…")
	}
	p, err := ff.Install(ctx, c, progress)
	if tty {
		fmt.Print("\r\x1b[K")
	}
	if err != nil {
		return err
	}
	if jsonOut {
		return printJSON(map[string]string{"path": p, "version": ff.Version(p)})
	}
	fmt.Printf("Installed FFmpeg %s\n%s\n", ff.Version(p), dim(p))
	return nil
}
