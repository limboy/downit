// Package cli is the downit command line.
package cli

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"downit/internal/config"
	"downit/internal/core"
	"downit/internal/ui"
)

// Version is set at build time with -ldflags "-X downit/internal/cli.Version=…".
var Version = "0.1.2"

// Exit codes.
const (
	exitOK      = 0
	exitFailed  = 1
	exitUsage   = 2
	exitStopped = 130
)

const mainHelp = `Downit downloads video and audio from the web.

Usage:
  downit                            open the app
  downit open                       open the app window
  downit browse [url]               open the app's built-in browser
  downit <url>...                   download, same as downit get <url>
  downit get <url>...              download one or more links
  downit info <url>                title, formats, playlist items
  downit formats <url>             the formats a link offers, to choose with -f
  downit list                      downloads so far
  downit subs                      subscriptions: add, remove, check
  downit settings [key [value]]    show or change settings
  downit sites                     sites with their own extractors
  downit ffmpeg                    the FFmpeg that converts: install, remove
  downit mcp                       serve AI agents over MCP on stdio

Every command takes --json. Run downit <command> --help for its flags.

Examples:
  downit https://youtu.be/jNQXAC9IVRw
  downit get -a <url>                  audio only
  downit get -q 720 -o ~/Movies <url>
  downit formats <url>                 then: downit get -f 137+140 <url>
`

func usageErr(format string, a ...any) error { return &core.UsageError{Msg: fmt.Sprintf(format, a...)} }

// Main runs the command line and returns the exit code.
func Main(args []string) int {
	if len(args) == 0 {
		fmt.Print(mainHelp)
		return exitOK
	}
	ctx, discard, cleanup := interrupts()
	defer cleanup()

	cmd, rest := args[0], args[1:]
	var err error
	switch cmd {
	case "-h", "--help", "help":
		if len(rest) > 0 {
			return Main([]string{rest[0], "--help"})
		}
		fmt.Print(mainHelp)
		return exitOK
	case "-v", "--version", "version":
		fmt.Println("downit", Version)
		return exitOK
	case "get":
		return cmdGet(ctx, discard, rest)
	case "info":
		err = cmdInfo(ctx, rest)
	case "formats":
		err = cmdFormats(ctx, rest)
	case "list":
		err = cmdList(rest)
	case "subs":
		return cmdSubs(ctx, discard, rest)
	case "settings":
		err = cmdSettings(rest)
	case "sites":
		err = cmdSites(rest)
	case "ffmpeg":
		err = cmdFFmpeg(ctx, rest)
	case "mcp":
		err = cmdMCP(ctx, rest)
	case "open", "browse":
		err = usageErr("usage: downit %s [url]", cmd)
	default:
		if strings.Contains(cmd, "://") || strings.HasPrefix(cmd, "-") {
			return cmdGet(ctx, discard, args)
		}
		err = usageErr("unknown command %q; run `downit --help`", cmd)
	}
	return exitCode(ctx, err)
}

func exitCode(ctx context.Context, err error) int {
	if err == nil {
		return exitOK
	}
	if errors.Is(err, errHelp) {
		return exitOK
	}
	if ctx.Err() != nil || errors.Is(err, context.Canceled) {
		return exitStopped
	}
	fmt.Fprintln(os.Stderr, "downit:", err)
	var ue *core.UsageError
	if errors.As(err, &ue) {
		return exitUsage
	}
	return exitFailed
}

var errHelp = errors.New("help shown")

// interrupts: the first Ctrl-C stops downloads (and saves live recordings),
// the second throws recordings away, the third leaves at once.
func interrupts() (context.Context, <-chan struct{}, func()) {
	ctx, cancel := context.WithCancel(context.Background())
	discard := make(chan struct{})
	sig := make(chan os.Signal, 3)
	signal.Notify(sig, os.Interrupt, syscall.SIGTERM)
	go func() {
		n := 0
		for range sig {
			n++
			switch n {
			case 1:
				cancel()
			case 2:
				close(discard)
				go func() { time.Sleep(3 * time.Second); os.Exit(exitStopped) }()
			default:
				os.Exit(exitStopped)
			}
		}
	}()
	return ctx, discard, func() { signal.Stop(sig); cancel() }
}

// reporter picks how to show progress.
func reporter(jsonOut, quiet bool) (ui.Reporter, func()) {
	switch {
	case jsonOut:
		return &ui.JSON{W: os.Stdout}, func() {}
	case quiet:
		return &ui.Quiet{Out: os.Stdout, Err: os.Stderr}, func() {}
	case ui.IsTerminal(os.Stdout):
		t := ui.NewTTY(os.Stdout, os.Stderr)
		return t, t.Close
	default:
		return &ui.Plain{Out: os.Stdout, Err: os.Stderr}, func() {}
	}
}

func printJSON(v any) error {
	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	enc.SetEscapeHTML(false)
	return enc.Encode(v)
}

func helpOr(f *flags, args []string, help string) error {
	h := f.boolean("h", "help", "show this help")
	if err := f.parse(args); err != nil {
		return usageErr("%v", err)
	}
	if *h {
		fmt.Print(help)
		fmt.Print("\nFlags:\n" + f.usage())
		return errHelp
	}
	return nil
}

// ---- get -------------------------------------------------------------------------

const getHelp = `Usage: downit get [flags] <url>...

Downloads each link with your settings. Playlists and channels download every
item unless --items picks some. Stop with Ctrl-C and run it again to resume.
A live stream records until Ctrl-C, which saves it; a second Ctrl-C discards it.
`

func cmdGet(ctx context.Context, discard <-chan struct{}, args []string) int {
	f := newFlags()
	var o core.Options
	output := f.str("o", "output", "DIR", "save into this folder")
	audio := f.boolean("a", "audio", "audio only, saved as M4A")
	quality := f.str("q", "quality", "Q", "best, 2160, 1440, 1080, 720, 480 or 360")
	format := f.str("f", "format", "IDS", "format IDs from `downit formats`, such as 137+140")
	to := f.str("", "to", "FORMAT", "convert to mp4, mkv, mov, webm, m4a, mp3, opus, flac or wav")
	input := f.str("i", "input", "FILE", "read links from a file, one per line; - reads stdin")
	items := f.str("", "items", "1,3,5-7", "choose playlist items")
	section := f.str("", "section", "1:00-2:30", "keep only that part; 1:00- runs to the end")
	subs := f.str("", "subs,sub-langs", "en,de", "download subtitles in these languages (en,de, all, or auto)")
	subsOnly := f.boolean("", "subs-only", "download only subtitles, without video or audio")
	subFiles := f.boolean("", "sub-files", "save subtitles beside the video instead of embedding")
	subFormat := f.str("", "sub-format", "FMT", "subtitle file format: vtt or srt")
	sRemove := f.str("", "sponsors-remove", "CATS", "cut SponsorBlock segments: default, all, or sponsor,intro,…")
	sMark := f.str("", "sponsors-mark", "CATS", "mark SponsorBlock segments as chapters instead")
	name := f.str("", "name", "TEMPLATE", "file name: {title} {site} {author} {quality} {date} {id}")
	cookies := f.str("", "cookies", "FILE", "use this Netscape cookie file (default: settings cookies)")
	noCookies := f.boolean("", "no-cookies", "use no cookies at all")
	headers := f.strSlice("H", "header", "K:V", "add an HTTP header (repeatable)")
	referer := f.str("", "referer", "URL", "send this Referer HTTP header")
	rate := f.str("", "rate", "2M", "speed limit")
	proxy := f.str("", "proxy", "URL", "proxy, e.g. socks5://127.0.0.1:1080")
	force := f.boolean("", "force", "download even if the file already exists")
	ms := f.boolean("", "media-server", "lay out files for Plex, Jellyfin, Emby and Kodi")
	jsonOut := f.boolean("", "json", "one JSON event per line")
	quiet := f.boolean("", "quiet", "print only the files' paths")
	if err := helpOr(f, args, getHelp); err != nil {
		return exitCode(ctx, err)
	}
	urls := f.args
	if *input != "" {
		more, err := readLinks(*input)
		if err != nil {
			return exitCode(ctx, usageErr("--input: %v", err))
		}
		urls = append(urls, more...)
	}
	if len(urls) == 0 {
		return exitCode(ctx, usageErr("give a link: downit get <url>"))
	}
	for _, u := range urls {
		if !strings.Contains(u, "://") {
			return exitCode(ctx, usageErr("%q is not a link", u))
		}
	}
	hdrs, err := parseHeaders(*headers, *referer)
	if err != nil {
		return exitCode(ctx, usageErr("%v", err))
	}
	o = core.Options{Output: *output, Audio: *audio, Quality: *quality, Formats: *format, To: *to, Items: *items, Section: *section,
		SubLangs: *subs, SubsOnly: *subsOnly, SubFiles: *subFiles, SubFormat: *subFormat, SponsorsRemove: *sRemove, SponsorsMark: *sMark, Name: *name, CookieFile: *cookies, NoCookies: *noCookies,
		Rate: *rate, Proxy: *proxy, Force: *force, MediaServer: *ms, Headers: hdrs, Source: "cli"}
	s, err := config.Load()
	if err != nil {
		return exitCode(ctx, err)
	}
	rep, closeRep := reporter(*jsonOut, *quiet)
	r, err := core.New(s, o, rep)
	if err != nil {
		closeRep()
		return exitCode(ctx, err)
	}
	r.Discard = discard
	results := r.Run(ctx, urls)
	closeRep()
	code := exitOK
	for _, res := range results {
		if res.Err != nil && !res.Stopped {
			code = exitFailed
		}
	}
	if ctx.Err() != nil {
		code = exitStopped
	}
	return code
}

func parseHeaders(raw []string, referer string) (map[string]string, error) {
	if len(raw) == 0 && strings.TrimSpace(referer) == "" {
		return nil, nil
	}
	out := map[string]string{}
	for _, h := range raw {
		k, v, ok := strings.Cut(h, ":")
		k = strings.TrimSpace(k)
		if !ok || k == "" {
			return nil, fmt.Errorf("--header %q: use Name: Value", h)
		}
		out[k] = strings.TrimSpace(v)
	}
	if r := strings.TrimSpace(referer); r != "" {
		out["Referer"] = r
	}
	return out, nil
}

func readLinks(name string) ([]string, error) {
	var r io.Reader
	if name == "-" {
		r = os.Stdin
	} else {
		f, err := os.Open(config.ExpandHome(name))
		if err != nil {
			return nil, err
		}
		defer f.Close()
		r = f
	}
	var out []string
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 1<<20), 1<<20)
	for sc.Scan() {
		l := strings.TrimSpace(sc.Text())
		if l == "" || strings.HasPrefix(l, "#") || strings.HasPrefix(l, ";") {
			continue
		}
		out = append(out, l)
	}
	return out, sc.Err()
}
