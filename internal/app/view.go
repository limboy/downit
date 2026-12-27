package app

import (
	"fmt"
	"path/filepath"
	"strings"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"

	"downit/internal/core"
	"downit/internal/extract"
	dui "downit/internal/ui"
)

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
	} else if c.Shortcut(ui.Cmd, ui.KeyF) {
		a.page = "downloads"
		a.focusSearch = true
	} else if c.Shortcut(ui.Cmd, ui.KeyL) {
		if a.page == "browser" {
			a.focusAddr = true
		} else {
			a.page = "downloads"
			a.focusLink = true
		}
	} else if c.Shortcut(ui.Cmd, ui.KeyI) {
		if a.page == "browser" && a.browserURL != "" {
			a.openInspect(a.browserURL)
		} else if len(links(a.link)) > 0 {
			a.openInspect(a.link)
		}
	}

	bar := c.TitleBar()
	ui.Row(c).Fill().AlignItems(ui.Stretch).Children(func() {
		ui.Column(c).Width(200).Background(t.Surface).BorderWidth(0, 1, 0, 0).BorderColor(t.Border).Children(func() {
			if bar.Bottom > 0 {
				ui.Box(c).Height(bar.Bottom).DragWindow()
			}
			ui.Sidebar(c, &a.page, func() {
				ui.SidebarSection(c, "Downit", nil, func() {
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
				})
			}).Grow(1)
		})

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

	a.inspectModal(c)
	a.errorDetailsModal(c)
	a.deleteFileDialog(c)
}

// ---- downloads ---------------------------------------------------------------------------

func (a *App) visibleItems() []*item {
	q := strings.ToLower(strings.TrimSpace(a.search))
	if a.filterMode == 0 && q == "" {
		return a.items
	}
	var out []*item
	for _, it := range a.items {
		switch a.filterMode {
		case 1:
			if !it.status.active() {
				continue
			}
		case 2:
			if it.status != stDone {
				continue
			}
		case 3:
			if it.status != stFailed && it.status != stStopped {
				continue
			}
		}
		if q != "" {
			if !strings.Contains(strings.ToLower(it.title), q) &&
				!strings.Contains(strings.ToLower(it.site), q) &&
				!strings.Contains(strings.ToLower(it.url), q) &&
				!strings.Contains(strings.ToLower(it.path), q) {
				continue
			}
		}
		out = append(out, it)
	}
	return out
}

func (a *App) downloadsView(c *ui.Context) {
	t := c.Theme()
	// The link field and the choices for what to download.
	ui.Row(c).Gap(8).Padding(14, 16).AlignItems(ui.Center).BorderWidth(0, 0, 1, 0).BorderColor(t.Border).DragWindow().Children(func() {
		in := ui.TextInput(c.Key("link"), &a.link).Placeholder("Paste a link…").Label("Link").Grow(1)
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
			if m.Item("Audio only ("+af+")").Radio(a.audioIdx == 1).Chosen() {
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
			if n := a.download(a.link); n > 0 {
				a.link = ""
				a.schedulePeek("")
			} else {
				c.Toast("That isn't a link")
			}
		}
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
				a.start(offer, a.audioIdx == 1, a.quality, nil)
				a.clipOffer = ""
			}
			if a.iconButton(c, "offer-no", icClose, "Dismiss") {
				a.clipOffer = ""
			}
		})
	}

	// Filter and search bar when there are downloads.
	if len(a.items) > 0 {
		ui.Row(c).Gap(10).Padding(8, 16).AlignItems(ui.Center).BorderWidth(0, 0, 1, 0).BorderColor(t.Border).Children(func() {
			ui.Segmented(c.Key("flt-mode"), &a.filterMode, "All", "Active", "Done", "Failed")
			ui.Row(c).Grow(1)
			sf := ui.SearchField(c.Key("flt-search"), &a.search).Placeholder("Search downloads… (⌘F)").Width(220)
			if a.focusSearch {
				a.focusSearch = false
				sf.Focus()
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
		ui.List(c.Key("items"), &a.list, len(vis), func(i int) {
			a.row(c, vis[i])
		}).Grow(1).Children(func() {
			if len(a.items) == 0 {
				a.emptyState(c)
			} else if len(vis) == 0 {
				ui.Column(c).Fill().Center().Gap(8).Padding(32).Children(func() {
					ui.Icon(c, icSearch).FontSize(28).TextColor(t.TextMuted)
					ui.Text(c, "No matching downloads").Bold()
					if ui.Button(c.Key("flt-reset"), "Clear Filter").Clicked() {
						a.filterMode = 0
						a.search = ""
					}
				})
			}
		})
	})

	// Footer: counts and clearing.
	active := a.activeCount()
	finished := len(a.items) - active
	failedCount := 0
	for _, it := range a.items {
		if it.status == stFailed {
			failedCount++
		}
	}
	if len(a.items) > 0 {
		ui.Row(c).Gap(8).Padding(8, 16).AlignItems(ui.Center).BorderWidth(1, 0, 0, 0).BorderColor(t.Border).Children(func() {
			noun := "downloads"
			if len(a.items) == 1 {
				noun = "download"
			}
			label := fmt.Sprintf("%d %s", len(a.items), noun)
			if active > 0 {
				label = fmt.Sprintf("%d running · %d finished", active, finished)
			}
			ui.Text(c, label).FontSize(12).TextColor(t.TextMuted).FontFeatures("tnum").Grow(1)
			if active > 1 {
				if ui.Button(c.Key("stop-all"), "Stop All").Clicked() {
					a.stopAll()
				}
			}
			if failedCount > 0 {
				if ui.Button(c.Key("retry-failed"), fmt.Sprintf("Retry Failed (%d)", failedCount)).Clicked() {
					a.retryAllFailed()
				}
			}
			if ui.Button(c.Key("open-folder"), "Open Folder").Clicked() {
				go mygo.Shell.OpenPath(a.settings.Folder)
			}
			if ui.Button(c.Key("clear"), "Clear Finished").Disabled(finished == 0).Clicked() {
				a.clearFinished()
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
		ui.Text(c, strings.Join(names, " · ")+", and pages that play video plainly.").
			TextColor(t.TextMuted).TextAlign(ui.Center).MaxWidth(520)
		ui.Text(c, "Need to sign in or catch an embedded video? Try the Browser tab.").FontSize(12).TextColor(t.TextMuted)
		ui.Text(c, "Files go to "+a.settings.Folder).FontSize(12).TextColor(t.TextMuted)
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
				if m.Item("Show in Finder").Chosen() {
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
			if m.Item("Inspect Link…").Chosen() {
				a.openInspect(it.url)
			}
			if it.status == stDone {
				if m.Item("Download Again").Chosen() {
					opts := core.Options{Audio: a.audioIdx == 1, Quality: a.quality, Force: true, Source: "app"}
					if opts.Quality == "best" {
						opts.Quality = ""
					}
					if it.job != nil {
						opts = it.job.opts
						opts.Force = true
					}
					a.startWithOptions(it.url, opts, nil)
				}
			} else {
				if m.Item("Try Again").Chosen() {
					a.retry(it)
				}
			}
			m.Separator()
			if m.Item("Remove from List").Chosen() {
				a.remove(it)
			}
			if it.status == stDone && it.path != "" && !it.missing {
				if m.Item("Delete File…").Chosen() {
					a.deleteAsk = it
					a.deleteDlg = true
				}
			}
		})
		if it.status == stDone && it.path != "" && r.DoubleClicked() {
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
				if it.quality == "audio" || isAudioPath(it.path) {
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
					if a.iconButton(c, "reveal", icFolder, "Show in Finder") {
						mygo.Shell.ShowItemInFolder(it.path)
					}
				} else {
					if a.iconButton(c, "retry", icRetry, "Download again") {
						a.retry(it)
					}
				}
			default:
				if it.status == stFailed && a.iconButton(c, "details", icInfo, "Error details") {
					a.errModal = it
					a.errOpen = true
				}
				if a.iconButton(c, "retry", icRetry, "Try again (picks up where it stopped)") {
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
	ui.Modal(c, &a.errOpen, func() {
		ui.Column(c).Width(480).Gap(10).Children(func() {
			ui.Text(c, "Download Failed").FontSize(16).Bold()
			ui.Text(c, it.title).Bold().SingleLine()
			ui.Text(c, it.url).FontSize(11).TextColor(t.TextMuted).SingleLine()
			ui.Scroll(c.Key("err-scroll")).MaxHeight(180).Padding(10).Radius(8).Background(t.Surface).Children(func() {
				ui.Text(c, it.errMsg).TextColor(t.Danger)
			})
			ui.Row(c).Gap(8).Justify(ui.End).Children(func() {
				if ui.Button(c.Key("err-cp"), "Copy Error").Clicked() {
					mygo.Clipboard.WriteText(it.url + "\n" + it.errMsg)
					c.Toast("Copied error")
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
	res := ui.AlertDialog(c, &a.deleteDlg, "Delete file?", "This deletes “"+filepath.Base(it.path)+"” from your disk.", "Cancel", "Delete")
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
		return it.errMsg
	case stStopped:
		if it.frac >= 0 {
			return fmt.Sprintf("Paused at %d%%", int(it.frac*100))
		}
		if it.done > 0 {
			return fmt.Sprintf("Paused at %s", dui.Bytes(it.done))
		}
		return "Paused. Try again to pick up where it left off."
	}
	if it.note != "" && it.status != stDone {
		add(it.note)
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
