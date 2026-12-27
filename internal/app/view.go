package app

import (
	"fmt"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"

	"downit/internal/extract"
	dui "downit/internal/ui"
)

const (
	sidebarWidth      = 200
	sidebarToggleSize = 28
	sidebarAnimDur    = 140 * time.Millisecond
)

func toggleSidebarShortcut() string {
	if runtime.GOOS == "darwin" {
		return "Ctrl+Cmd+S"
	}
	return "Ctrl+Alt+S"
}

// sidebarToggleTop centers the toggle button on the traffic lights when
// present (macOS places them near bar.Bottom, independent of bar.Height,
// which is taller under newer toolbars), and otherwise centers it on the
// 50px header bar.
func sidebarToggleTop(bar ui.TitleBar) float32 {
	const trafficLightHeight = 14
	centerY := float32(25)
	if bar.Bottom > 0 {
		centerY = bar.Bottom - trafficLightHeight/2
	}
	return max(0, centerY-sidebarToggleSize/2)
}

// sidebarTopSpace reserves room above the sidebar items for the window
// controls and toggle button.
func sidebarTopSpace(bar ui.TitleBar) float32 {
	return max(bar.Bottom, sidebarToggleTop(bar)+sidebarToggleSize)
}

// headerLeftPad leaves room for window controls and the sidebar toggle button,
// interpolating smoothly as the sidebar collapses or expands.
func (a *App) headerLeftPad(bar ui.TitleBar, base float32) float32 {
	collapsed := max(base, bar.Left+8+sidebarToggleSize+8)
	return collapsed + (base-collapsed)*a.sidebarShown
}

// view builds the window: a sidebar of pages and the page chosen.
func (a *App) view(c *ui.Context) {
	t := c.Theme()
	for _, msg := range a.toasts {
		c.Toast(msg)
	}
	a.toasts = nil

	if c.Shortcut(ui.Cmd, ui.Key1) {
		a.page = "downloads"
	} else if c.Shortcut(ui.Cmd, ui.Key2) {
		a.page = "browser"
	} else if c.Shortcut(ui.Cmd, ui.Key3) {
		a.page = "subs"
	} else if c.Shortcut(ui.Cmd, ui.KeyComma) {
		a.page = "settings"
	} else if c.Shortcut(ui.Cmd, ui.KeyL) {
		a.focusEntry()
	} else if c.Shortcut(ui.Cmd, ui.KeyI) {
		if a.page == "browser" && a.browserURL != "" {
			a.openInspect(a.browserURL)
		} else if len(links(a.link)) > 0 {
			a.openInspect(a.link)
		}
	}

	bar := c.TitleBar()
	toggleTop := sidebarToggleTop(bar)
	topSpace := sidebarTopSpace(bar)
	row := ui.Row(c).Fill().AlignItems(ui.Stretch)
	target := float32(1)
	if a.sidebarHidden {
		target = 0
	}
	shown := row.Animate("sidebar", target, sidebarAnimDur)
	a.sidebarShown = shown
	row.Children(func() {
		if w := sidebarWidth * shown; w > 0 {
			ui.Row(c).Width(w).Shrink(0).AlignItems(ui.Stretch).Clip().Children(func() {
				ui.Column(c).Width(sidebarWidth).Shrink(0).Margin(0, 0, 0, w-sidebarWidth).Background(t.Surface).Children(func() {
					ui.Box(c).Height(topSpace).Shrink(0).DragWindow()
					ui.Sidebar(c, &a.page, func() {
						ui.SidebarItem(c, "downloads", icDownload, "Downloads").Children(func() {
							if n := a.activeCount(); n > 0 {
								ui.Badge(c, fmt.Sprint(n))
							}
						})
						ui.SidebarItem(c, "browser", icGlobe, "Browser").Children(func() {
							if n := len(a.visibleStreams()); n > 0 {
								ui.Badge(c, fmt.Sprint(n))
							}
						})
						ui.SidebarItem(c, "subs", icSubs, "Subscriptions").Children(func() {
							if len(a.subs) > 0 {
								ui.Badge(c, fmt.Sprint(len(a.subs)))
							}
						})
						ui.SidebarItem(c, "settings", icSettings, "Settings")
					}).Grow(1)
				})
			})
			ui.Box(c).Width(1).Background(t.Border)
		}

		ui.Column(c).Grow(1).MinWidth(0).Children(func() {
			switch a.page {
			case "browser":
				a.browserView(c)
			case "subs":
				a.subsView(c)
			case "settings":
				a.settingsView(c)
			default:
				a.downloadsView(c)
			}
		})
	})

	label := "Hide Sidebar"
	if a.sidebarHidden {
		label = "Show Sidebar"
	}
	hint := " (⌃⌘S)"
	if runtime.GOOS != "darwin" {
		hint = " (Ctrl+Alt+S)"
	}
	toggle := a.iconButtonEl(c, "toggle-sidebar", icSidebar, label).
		Absolute().Left(bar.Left + 8).Top(toggleTop).
		Tooltip(label + hint).Expanded(!a.sidebarHidden)
	if toggle.Clicked() {
		a.sidebarHidden = !a.sidebarHidden
	}

	a.inspectModal(c)
	a.errorDetailsModal(c)
	a.deleteFileDialog(c)
	a.unsubscribeDialog(c)
}

// ---- downloads ---------------------------------------------------------------------------

func (a *App) visibleItems() []*item {
	if a.filterMode == 0 {
		return a.items
	}
	var out []*item
	for _, it := range a.items {
		switch a.filterMode {
		case 1:
			if !it.status.active() && it.status != stStopped {
				continue
			}
		case 2:
			if it.status != stDone {
				continue
			}
		case 3:
			if it.status != stFailed {
				continue
			}
		}
		out = append(out, it)
	}
	return out
}

func (a *App) downloadsView(c *ui.Context) {
	t := c.Theme()
	bar := c.TitleBar()
	// The link field and the choices for what to download.
	// In a narrow window the choices go on a line of their own.
	ui.Row(c).Wrap().Gap(8).Padding(10, 16, 10, a.headerLeftPad(bar, 16)).AlignItems(ui.Center).BorderWidth(0, 0, 1, 0).BorderColor(t.Border).DragWindow().Children(func() {
		in := ui.TextInput(c.Key("link"), &a.link).Placeholder("Paste a link…").Label("Link").Grow(1).Basis(220).MinWidth(220)
		if a.focusLink {
			a.focusLink = false
			in.Focus()
		}
		if in.Changed() {
			if a.link != "" {
				a.clipOffer = ""
			}
			a.schedulePeek(a.link)
		}
		ui.Row(c).Wrap().Gap(8).AlignItems(ui.Center).Children(func() {
			mediaLabel := "Video · " + qualityLabel(a.quality)
			if a.audioIdx == 1 {
				af := strings.ToUpper(a.settings.AudioFormat)
				if af == "" {
					af = "M4A"
				}
				mediaLabel = "Audio (" + af + ")"
			}
			ui.PopoverMenuButton(c.Key("media-sel"), mediaLabel, func(m *ui.Menu) {
				m.Item("Video").Disabled(true)
				for _, q := range qualities {
					if m.Item(qualityLabel(q)).Radio(a.audioIdx == 0 && a.quality == q).Chosen() {
						a.audioIdx = 0
						a.quality = q
					}
				}
				m.Separator()
				m.Item("Audio").Disabled(true)
				af := strings.ToUpper(a.settings.AudioFormat)
				if af == "" {
					af = "M4A"
				}
				if m.Item("Audio only (" + af + ")").Radio(a.audioIdx == 1).Chosen() {
					a.audioIdx = 1
				}
			}).Label("Format").Disabled(a.subsOnly)

			ui.PopoverMenuButton(c.Key("subs-sel"), a.subButtonLabel(), func(m *ui.Menu) {
				cur := strings.TrimSpace(a.subLangs)
				if m.Item("Off").Radio(!a.subsOnly && cur == "").Chosen() {
					a.subsOnly = false
					a.subLangs = ""
				}
				if m.Item("Subtitles only").Checked(a.subsOnly).Chosen() {
					a.subsOnly = !a.subsOnly
					if a.subsOnly && strings.TrimSpace(a.subLangs) == "" {
						a.subLangs = "all"
					}
				}
				if !a.subsOnly && a.audioIdx == 0 && a.settings.EmbedSubs {
					if m.Item("Save beside video").Checked(a.subFiles).Chosen() {
						a.subFiles = !a.subFiles
					}
				}
				m.Separator()
				m.Item("Languages").Disabled(true)
				if m.Item("All languages").Radio(strings.EqualFold(cur, "all")).Chosen() {
					a.subLangs = "all"
				}
				if m.Item("Auto-captions").Radio(strings.EqualFold(cur, "auto")).Chosen() {
					a.subLangs = "auto"
				}
				if a.peekBusy && len(a.peekSubs) == 0 {
					m.Separator()
					m.Item("Checking available subtitles…").Disabled(true)
				} else if tracks := uniqueSubTracks(a.peekSubs); len(tracks) > 0 {
					m.Separator()
					m.Item("Available").Disabled(true)
					for _, tr := range tracks {
						lbl := tr.Lang
						if tr.Name != "" && tr.Name != tr.Lang {
							lbl += " · " + tr.Name
						}
						if tr.Auto {
							lbl += " (auto)"
						}
						if m.Item(lbl).Checked(hasSubLang(a.subLangs, tr.Lang)).Chosen() {
							a.subLangs = toggleSubLang(a.subLangs, tr.Lang)
						}
					}
				}
			}).Label("Subtitles")

			hasLinks := len(links(a.link)) > 0
			if ui.Button(c.Key("inspect"), "Inspect").Disabled(!hasLinks).Tooltip("Choose format, playlist items, section or subtitles (⌘I)").Clicked() {
				a.openInspect(a.link)
			}
			go1 := ui.PrimaryButton(c.Key("go"), "Download").Disabled(!hasLinks)
			if go1.Clicked() || in.Submitted() {
				switch n := len(links(a.link)); {
				case n > 0:
					started, running := a.download(a.link)
					if running > 0 || n > 1 {
						c.Toast(startedText(started, running))
					}
					a.link = ""
					a.schedulePeek("")
				case strings.TrimSpace(a.link) != "":
					c.Toast("That isn't a link. Links start with https://")
				}
			}
		})
	})

	// A link that was just copied, offered with one click.
	if a.clipOffer != "" {
		offer := a.clipOffer
		ui.Row(c).Gap(10).Padding(8, 16).AlignItems(ui.Center).Background(t.Surface).BorderWidth(0, 0, 1, 0).BorderColor(t.Border).Children(func() {
			ui.Icon(c, icClip).TextColor(t.TextMuted)
			ui.Text(c, "Copied: "+shortLink(offer)).SingleLine().Grow(1).TextColor(t.TextMuted)
			if ui.Button(c.Key("offer-inspect"), "Inspect").Clicked() {
				a.clipOffer = ""
				a.openInspect(offer)
			}
			if ui.Button(c.Key("offer-go"), "Download").Clicked() {
				if !a.start(offer) {
					c.Toast(startedText(0, 1))
				}
				a.clipOffer = ""
			}
			if a.iconButton(c, "offer-no", icClose, "Dismiss") {
				a.clipOffer = ""
			}
		})
	}

	// Filters and clearing, when there are downloads.
	if len(a.items) > 0 {
		ui.Row(c).Gap(10).Padding(8, 16).AlignItems(ui.Center).BorderWidth(0, 0, 1, 0).BorderColor(t.Border).Children(func() {
			ui.Segmented(c.Key("flt-mode"), &a.filterMode, "All", "Active", "Done", "Failed")
			ui.Row(c).Grow(1)
			finished := slices.ContainsFunc(a.items, func(it *item) bool { return it.status == stDone || it.status == stFailed })
			if ui.Button(c.Key("clear"), "Clear Finished").Disabled(!finished).Tooltip("Take done and failed downloads off the list; files stay").Clicked() {
				a.clearFinished()
			}
		})
	}

	a.visible = a.visibleItems()
	vis := a.visible

	// Drop zone around the queue list for dropping text files of links.
	dropZone := ui.Column(c).Grow(1).MinHeight(0)
	if files := dropZone.DroppedFiles(); files != nil {
		a.handleDroppedFiles(files)
	}
	if dropZone.FileDragOver() {
		dropZone.Border(2, t.Accent)
	}
	dropZone.Children(func() {
		if len(a.items) == 0 {
			a.emptyState(c)
			return
		}
		ui.List(c.Key("items"), &a.list, len(vis), func(i int) {
			a.row(c, vis[i])
		}).Grow(1).Children(func() {
			if len(vis) == 0 {
				ui.Column(c).Fill().Center().Gap(8).Padding(32).Children(func() {
					ui.Icon(c, icDownload).FontSize(28).TextColor(t.TextMuted)
					ui.Text(c, "No matching downloads").Bold()
					if ui.Button(c.Key("flt-reset"), "Show All").Clicked() {
						a.filterMode = 0
					}
				})
			}
		})
	})

	// Footer: counts, and what goes for all of them.
	active := a.activeCount()
	paused, failed := 0, 0
	for _, it := range a.items {
		switch it.status {
		case stStopped:
			paused++
		case stFailed:
			failed++
		}
	}
	finished := len(a.items) - active - paused
	if len(a.items) > 0 {
		ui.Row(c).Gap(8).Padding(8, 16).AlignItems(ui.Center).BorderWidth(1, 0, 0, 0).BorderColor(t.Border).Children(func() {
			label := count(len(a.items), "download")
			if active+paused > 0 {
				var parts []string
				for _, p := range []struct {
					n    int
					what string
				}{{active, "running"}, {paused, "paused"}, {finished, "finished"}} {
					if p.n > 0 {
						parts = append(parts, fmt.Sprintf("%d %s", p.n, p.what))
					}
				}
				label = strings.Join(parts, " · ")
			}
			ui.Text(c, label).SingleLine().FontSize(12).TextColor(t.TextMuted).FontFeatures("tnum").Grow(1).MinWidth(0)
			if active > 1 {
				if ui.Button(c.Key("stop-all"), "Pause All").Clicked() {
					a.stopAll()
				}
			} else if active == 0 && paused > 1 {
				if ui.Button(c.Key("resume-all"), "Resume All").Clicked() {
					a.retryAll(stStopped)
				}
			}
			if failed > 0 {
				if ui.Button(c.Key("retry-failed"), fmt.Sprintf("Retry Failed (%d)", failed)).Clicked() {
					a.retryAll(stFailed)
				}
			}
			if a.iconButton(c, "open-folder", icFolder, "Open the downloads folder") {
				go mygo.Shell.OpenPath(a.settings.Folder)
			}
		})
	}
}

func qualityLabel(q string) string {
	switch q {
	case "", "best":
		return "Best"
	case "2160":
		return "2160p (4K)"
	default:
		return q + "p"
	}
}

func (a *App) subButtonLabel() string {
	cur := strings.TrimSpace(a.subLangs)
	if a.subsOnly {
		if cur == "" {
			cur = "all"
		}
		return "Subtitles only (" + cur + ")"
	}
	if cur != "" {
		return "Subtitles: " + cur
	}
	if a.peekBusy && len(links(a.link)) == 1 {
		return "Subtitles…"
	}
	if n := len(uniqueSubTracks(a.peekSubs)); n > 0 {
		return fmt.Sprintf("Subtitles (%d)", n)
	}
	return "Subtitles: Off"
}

func (a *App) emptyState(c *ui.Context) {
	t := c.Theme()
	ui.Column(c).Fill().Center().Gap(10).Padding(40).Children(func() {
		ui.Icon(c, icDownload).FontSize(40).TextColor(t.TextMuted)
		ui.Text(c, "Paste a link to download it").FontSize(17).Bold()
		var names []string
		for _, s := range extract.Sites {
			names = append(names, s.Name)
		}
		ui.Text(c, strings.Join(names, " · ")+", and most pages with a plain video.").
			TextColor(t.TextMuted).TextAlign(ui.Center).MaxWidth(520)
		ui.Text(c, "Need to sign in, or to catch an embedded video? Use the Browser tab.").FontSize(12).TextColor(t.TextMuted).TextAlign(ui.Center)
		ui.Text(c, "Files go to "+tildePath(a.settings.Folder)).FontSize(12).TextColor(t.TextMuted).TextAlign(ui.Center)
		if a.ffPath == "" {
			// Without it the best qualities, which come without sound, are out of reach.
			ui.Row(c).Gap(12).Margin(8, 0, 0, 0).Padding(10, 14).Radius(8).AlignItems(ui.Center).Background(t.Surface).MaxWidth(520).Children(func() {
				ui.Text(c, "FFmpeg isn't installed. It joins high-quality video with its sound, and converts files.").FontSize(12).TextColor(t.TextMuted).Grow(1).MinWidth(0)
				if a.ffBusy {
					ui.Progress(c, a.ffProgress).Label("Downloading FFmpeg").Width(110)
				} else if ui.Button(c.Key("empty-ff"), "Install").Clicked() {
					a.installFFmpeg()
				}
			})
		}
	})
}

// row draws one download.
func (a *App) row(c *ui.Context, it *item) {
	t := c.Theme()
	a.wantThumb(it)
	r := ui.Row(c.Key(it.key)).Gap(12).Padding(10, 16).AlignItems(ui.Center).BorderWidth(0, 0, 1, 0).BorderColor(t.Border)
	if !it.status.active() {
		r.ContextMenu(func(m *ui.Menu) {
			if it.status == stDone && it.path != "" && !it.missing {
				path := it.path
				if m.Item("Open").Chosen() {
					go mygo.Shell.OpenPath(path)
				}
				if m.Item(revealLabel()).Chosen() {
					mygo.Shell.ShowItemInFolder(path)
				}
				m.Separator()
			}
			if it.status == stFailed {
				if m.Item("View Error Details").Chosen() {
					a.errModal = it
					a.errOpen = true
				}
			}
			if m.Item("Copy Link").Chosen() {
				mygo.Clipboard.WriteText(it.url)
				c.Toast("Copied link")
			}
			if m.Item("Open in Browser Tab").Chosen() {
				a.browse(it.url)
			}
			if m.Item("Inspect Link…").Chosen() {
				a.openInspect(it.url)
			}
			if it.status == stDone {
				if m.Item("Download Again").Chosen() {
					a.downloadAgain(it)
				}
			} else {
				label := "Try Again"
				if it.status == stStopped {
					label = "Resume"
				}
				if m.Item(label).Chosen() {
					a.retry(it)
				}
			}
			m.Separator()
			if m.Item("Remove from List").Chosen() {
				a.remove(it)
			}
			if it.status == stDone && it.path != "" && !it.missing {
				if m.Item("Move File to " + trashName() + "…").Chosen() {
					a.deleteAsk = it
					a.deleteDlg = true
				}
			}
		})
		if it.status == stDone && it.path != "" && !it.missing && r.DoubleClicked() {
			go mygo.Shell.OpenPath(it.path)
		} else if it.status == stFailed && r.DoubleClicked() {
			a.errModal = it
			a.errOpen = true
		}
	}
	r.Children(func() {
		// Thumbnail, or a placeholder of the kind of file.
		ui.Box(c).Size(96, 54).Radius(6).Clip().Background(t.Surface).Center().Children(func() {
			if it.thumb != nil {
				ui.Image(c, it.thumb).Size(96, 54).Fit(ui.Cover)
			} else {
				ic := icFilm
				if it.quality == "audio" || isAudioPath(it.path) || (it.job != nil && it.job.opts.Audio) {
					ic = icMusic
				}
				ui.Icon(c, ic).FontSize(20).TextColor(t.TextMuted)
			}
		})

		ui.Column(c).Grow(1).MinWidth(0).Gap(4).Children(func() {
			ui.Text(c, it.title).SingleLine().Bold()
			ui.Text(c, a.statusLine(it)).SingleLine().FontSize(12).TextColor(a.statusColor(c, it)).FontFeatures("tnum")
			switch {
			case it.status == stLooking || it.status == stProcessing:
				ui.Progress(c, -1).Label(a.statusLine(it)).Height(4)
			case it.status == stDownloading && it.live:
				ui.Progress(c, -1).Label("Recording").Height(4).TextColor(t.Danger)
			case it.status == stDownloading:
				ui.Progress(c, it.frac).Label("Downloading").Height(4)
			case it.status == stStopped && it.frac >= 0:
				ui.Progress(c, it.frac).Label("Paused").Height(4).TextColor(t.TextMuted)
			}
		})

		// Actions.
		ui.Row(c).Gap(4).Children(func() {
			switch {
			case it.status.active():
				ic := icPause
				label := "Pause"
				if it.live {
					ic = icStop
					if it.job != nil && it.job.stopped.Load() {
						label = "Click again to discard recording"
					} else {
						label = "Stop and save the recording"
					}
				}
				if a.iconButton(c, "stop", ic, label) {
					a.stop(it)
				}
			case it.status == stDone:
				if it.path != "" && !it.missing {
					if a.iconButton(c, "open", icPlay, "Open") {
						go mygo.Shell.OpenPath(it.path)
					}
					if a.iconButton(c, "reveal", icFolder, revealLabel()) {
						mygo.Shell.ShowItemInFolder(it.path)
					}
				} else {
					if a.iconButton(c, "retry", icRetry, "Download again") {
						a.retry(it)
					}
				}
			default:
				if it.status == stFailed {
					if strings.Contains(friendlyError(it.errMsg), "Browser tab") && a.iconButton(c, "browse", icGlobe, "Open in Browser Tab") {
						a.browse(it.url)
					}
					if a.iconButton(c, "details", icInfo, "Error details") {
						a.errModal = it
						a.errOpen = true
					}
				}
				ic, label := icRetry, "Try again (picks up where it stopped)"
				if it.status == stStopped {
					ic, label = icDownload, "Resume"
				}
				if a.iconButton(c, "retry", ic, label) {
					a.retry(it)
				}
			}
			if !it.status.active() && a.iconButton(c, "remove", icClose, "Remove from list (the file stays)") {
				a.remove(it)
			}
		})
	})
}

func (a *App) errorDetailsModal(c *ui.Context) {
	if a.errModal == nil {
		a.errOpen = false
		return
	}
	t := c.Theme()
	it := a.errModal
	msg := friendlyError(it.errMsg)
	ui.Modal(c, &a.errOpen, func() {
		ui.Column(c).Width(480).Gap(10).Children(func() {
			ui.Text(c, "Download Failed").FontSize(16).Bold()
			ui.Text(c, it.title).Bold().SingleLine()
			ui.Text(c, it.url).FontSize(11).TextColor(t.TextMuted).SingleLine()
			ui.Scroll(c.Key("err-scroll")).MaxHeight(180).Padding(10).Radius(8).Background(t.Surface).Children(func() {
				ui.Text(c, msg).TextColor(t.Danger)
			})
			ui.Row(c).Gap(8).Justify(ui.End).Children(func() {
				if ui.Button(c.Key("err-cp"), "Copy Error").Clicked() {
					mygo.Clipboard.WriteText(it.url + "\n" + it.errMsg)
					c.Toast("Copied error")
				}
				// The way to what the message asks for.
				switch {
				case strings.Contains(msg, "in Settings"):
					if ui.Button(c.Key("err-settings"), "Open Settings").Clicked() {
						a.errOpen = false
						a.page = "settings"
					}
				case strings.Contains(msg, "Browser tab"):
					if ui.Button(c.Key("err-browse"), "Open in Browser Tab").Clicked() {
						a.errOpen = false
						a.browse(it.url)
					}
				}
				if ui.Button(c.Key("err-close"), "Close").Clicked() {
					a.errOpen = false
				}
				if ui.PrimaryButton(c.Key("err-retry"), "Try Again").Clicked() {
					a.errOpen = false
					a.retry(it)
				}
			})
		})
	})
}

func (a *App) deleteFileDialog(c *ui.Context) {
	if a.deleteAsk == nil {
		a.deleteDlg = false
		return
	}
	it := a.deleteAsk
	res := ui.AlertDialog(c, &a.deleteDlg, "Move the file to the "+trashName()+"?", "“"+filepath.Base(it.path)+"” also leaves the list.", "Cancel", "Move to "+trashName())
	if res == 1 {
		a.deleteFile(it)
		a.deleteAsk = nil
	} else if res == 0 || res == ui.AlertDismissed {
		a.deleteAsk = nil
	}
}

func (a *App) iconButtonEl(c *ui.Context, key string, ic *ui.SVG, label string) ui.Element {
	return ui.Button(c.Key(key), "").Label(label).Tooltip(label).Size(28, 28).Padding(0).Center().Radius(14).Children(func() {
		ui.Icon(c, ic).FontSize(15)
	})
}

func (a *App) iconButton(c *ui.Context, key string, ic *ui.SVG, label string) bool {
	return a.iconButtonEl(c, key, ic, label).Clicked()
}

func (a *App) statusLine(it *item) string {
	var parts []string
	add := func(s string) {
		if s != "" {
			parts = append(parts, s)
		}
	}
	switch it.status {
	case stWaiting:
		add(it.site)
		add(it.quality)
		add("Waiting for other downloads")
	case stLooking:
		return "Looking at the link…"
	case stProcessing:
		add(it.site)
		add(it.quality)
		add(it.stage + "…")
	case stDownloading:
		if it.live {
			return fmt.Sprintf("● Recording %s · %s · %s/s", dui.Clock(it.liveSecs), dui.Bytes(it.done), dui.Bytes(it.speed))
		}
		add(it.site)
		add(it.quality)
		if it.total > 0 && it.frac >= 0 {
			add(fmt.Sprintf("%d%% of %s", int(it.frac*100), dui.Bytes(it.total)))
		} else if it.done > 0 {
			add(dui.Bytes(it.done))
		}
		if it.speed > 0 {
			add(dui.Bytes(it.speed) + "/s")
		}
		if it.eta > 0 && it.speed > 0 {
			add(dui.Duration(float64(it.eta)) + " left")
		}
	case stDone:
		add(it.site)
		add(it.quality)
		if it.size > 0 {
			add(dui.Bytes(it.size))
		}
		if it.skipped {
			add("already downloaded")
		} else if it.path != "" && it.missing {
			add("file moved or deleted")
		} else if it.path != "" {
			add(filepath.Base(filepath.Dir(it.path)))
		}
	case stFailed:
		return friendlyError(it.errMsg)
	case stStopped:
		if it.frac >= 0 {
			return fmt.Sprintf("Paused at %d%%", int(it.frac*100))
		}
		if it.done > 0 {
			return fmt.Sprintf("Paused at %s", dui.Bytes(it.done))
		}
		return "Paused"
	}
	if it.note != "" && it.status != stDone {
		add(friendlyError(it.note))
	}
	return strings.Join(parts, " · ")
}

func (a *App) statusColor(c *ui.Context, it *item) ui.Color {
	t := c.Theme()
	switch it.status {
	case stFailed:
		return t.Danger
	case stDownloading:
		if it.live {
			return t.Danger
		}
	}
	return t.TextMuted
}

func isAudioPath(p string) bool {
	switch strings.ToLower(strings.TrimPrefix(filepath.Ext(p), ".")) {
	case "m4a", "mp3", "opus", "flac", "wav", "ogg", "aac":
		return true
	}
	return false
}
