package cli

import (
	"context"
	"fmt"
	"strconv"
	"time"

	"downit/internal/config"
	"downit/internal/core"
	"downit/internal/store"
	"downit/internal/ui"
)

const subsHelp = `Usage:
  downit subs                     list subscriptions, numbered
  downit subs add <url>           follow a channel or playlist
  downit subs remove <n|url>      stop following one
  downit subs check               download what's new

What a channel has when you add it counts as seen; add --all to download
it all on the next check. To check while you're away, run it from cron,
launchd or Task Scheduler:

  0 * * * * downit subs check --quiet  # every hour
`

func cmdSubs(ctx context.Context, discard <-chan struct{}, args []string) int {
	f := newFlags()
	jsonOut := f.boolean("", "json", "print JSON (events, for check)")
	quiet := f.boolean("", "quiet", "check: print only the paths of new files")
	audio := f.boolean("a", "audio", "add: download this subscription as audio")
	all := f.boolean("", "all", "add: download everything already there on the next check")
	if err := helpOr(f, args, subsHelp); err != nil {
		return exitCode(ctx, err)
	}
	a := f.args
	sub := "list"
	if len(a) > 0 {
		sub, a = a[0], a[1:]
	}
	s, err := config.Load()
	if err != nil {
		return exitCode(ctx, err)
	}
	switch sub {
	case "list", "ls":
		subs, err := store.Subscriptions()
		if err != nil {
			return exitCode(ctx, err)
		}
		if *jsonOut {
			if subs == nil {
				subs = []store.Subscription{}
			}
			return exitCode(ctx, printJSON(subs))
		}
		if len(subs) == 0 {
			fmt.Println("No subscriptions. Add one: downit subs add <channel or playlist url>")
			return exitOK
		}
		for i, x := range subs {
			checked := "never checked"
			if !x.LastChecked.IsZero() {
				checked = "checked " + ago(x.LastChecked)
			}
			fmt.Printf("%2d. %s\n    %s\n", i+1, bold(core.SubLabel(x)), dim(x.URL+" · "+checked))
		}
		return exitOK

	case "add":
		if len(a) != 1 {
			return exitCode(ctx, usageErr("give one link: downit subs add <url>"))
		}
		r, err := core.New(s, core.Options{Source: "subs"}, &ui.Collector{})
		if err != nil {
			return exitCode(ctx, err)
		}
		x, n, err := r.Subscribe(ctx, a[0], *audio, *all)
		if err != nil {
			return exitCode(ctx, err)
		}
		if *jsonOut {
			return exitCode(ctx, printJSON(x))
		}
		fmt.Printf("Subscribed to %s (%d items).\n", bold(core.SubLabel(x)), n)
		if *all {
			fmt.Println(dim("All of them download on the next downit subs check."))
		} else {
			fmt.Println(dim("New items download on downit subs check."))
		}
		return exitOK

	case "remove", "rm":
		if len(a) != 1 {
			return exitCode(ctx, usageErr("give a number from downit subs, or the link"))
		}
		x, err := core.Unsubscribe(a[0])
		if err != nil {
			return exitCode(ctx, err)
		}
		if *jsonOut {
			return exitCode(ctx, printJSON(x))
		}
		fmt.Printf("Unsubscribed from %s. Downloaded files stay.\n", core.SubLabel(x))
		return exitOK

	case "check":
		subs, err := store.Subscriptions()
		if err != nil {
			return exitCode(ctx, err)
		}
		if len(a) > 0 { // check just one: by number
			n, err := strconv.Atoi(a[0])
			if err != nil || n < 1 || n > len(subs) {
				return exitCode(ctx, usageErr("no subscription %q", a[0]))
			}
			subs = subs[n-1 : n]
		}
		rep, closeRep := reporter(*jsonOut, *quiet)
		defer closeRep()
		human := !*jsonOut && !*quiet
		code := exitOK
		total := 0
		for _, x := range subs {
			if ctx.Err() != nil {
				break
			}
			r, err := core.New(s, core.Options{Audio: x.Audio, Source: "subs"}, rep)
			if err != nil {
				return exitCode(ctx, err)
			}
			r.Discard = discard
			cr := r.CheckSubscription(ctx, x)
			total += cr.New
			if cr.Err != nil && ctx.Err() == nil {
				code = exitFailed
				rep.Emit(ui.Event{Kind: "error", URL: x.URL, Title: core.SubLabel(x), Error: cr.Err.Error()})
			}
			for _, res := range cr.Results {
				if res.Err != nil && !res.Stopped {
					code = exitFailed
				}
			}
			if human && cr.Err == nil && cr.New == 0 {
				fmt.Println(dim("· " + core.SubLabel(x) + ": nothing new"))
			}
		}
		if human && len(subs) == 0 {
			fmt.Println("No subscriptions. Add one: downit subs add <channel or playlist url>")
		}
		_ = total
		if ctx.Err() != nil {
			return exitStopped
		}
		return code
	}
	return exitCode(ctx, usageErr("unknown subs command %q: use add, remove or check", sub))
}

func ago(t time.Time) string {
	d := time.Since(t)
	switch {
	case d < time.Minute:
		return "just now"
	case d < time.Hour:
		return fmt.Sprintf("%d min ago", int(d.Minutes()))
	case d < 48*time.Hour:
		return fmt.Sprintf("%d h ago", int(d.Hours()))
	}
	return fmt.Sprintf("%d days ago", int(d.Hours()/24))
}
