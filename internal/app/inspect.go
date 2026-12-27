package app

import (
	"context"
	"fmt"
	"sort"
	"strconv"
	"strings"

	"github.com/egoist/mygo/ui"

	"downit/internal/core"
	"downit/internal/media"
	dui "downit/internal/ui"
)

type inspectState struct {
	open      bool
	url       string
	loading   bool
	errMsg    string
	media     *media.Media
	thumb     *ui.Bitmap
	cancel    context.CancelFunc
	audioIdx  int
	quality   string
	formatSel string // "auto" or format ID
	formatMap map[string]string
	formatOpt []string
	to        string
	section   string
	subs      string
	subsOnly  bool
	subFiles  bool
	sponsors  string

	// Playlist selection
	checked []bool
	filter  string
}

func (a *App) closeInspect() {
	if a.inspect.cancel != nil {
		a.inspect.cancel()
		a.inspect.cancel = nil
	}
	a.inspect.open = false
}

func (a *App) openInspect(rawURL string) {
	ls := links(rawURL)
	if len(ls) == 0 {
		a.toasts = append(a.toasts, "Paste a web link first")
		return
	}
	target := ls[0]
	if a.inspect.cancel != nil {
		a.inspect.cancel()
	}
	ctx, cancel := context.WithCancel(context.Background())
	a.inspect = inspectState{
		open:      true,
		url:       target,
		loading:   true,
		cancel:    cancel,
		audioIdx:  a.audioIdx,
		quality:   a.quality,
		formatSel: "auto",
		to:        "auto",
		subs:      a.subLangs,
		subsOnly:  a.subsOnly,
		subFiles:  a.subFiles,
		sponsors:  a.settings.Sponsors,
	}
	if a.inspect.subs == "" {
		a.inspect.subs = a.settings.Subs
	}
	if a.inspect.sponsors == "" {
		a.inspect.sponsors = "keep"
	}

	s := *a.settings
	go func() {
		_, _, _ = syncBrowserCookies()
		r, err := core.New(&s, core.Options{Source: "app"}, &dui.Collector{})
		var m *media.Media
		if err == nil {
			m, err = r.Extract(ctx, target)
		}
		if ctx.Err() != nil {
			return
		}
		var thumb *ui.Bitmap
		if err == nil && m != nil && m.Thumbnail != "" {
			if data, gerr := a.client.get(m.Thumbnail); gerr == nil {
				thumb, _ = ui.DecodeBitmap(data)
			}
		}
		a.update(func() {
			if !a.inspect.open || a.inspect.url != target {
				return
			}
			a.inspect.loading = false
			a.inspect.cancel = nil
			if err != nil {
				a.inspect.errMsg = err.Error()
				return
			}
			a.inspect.media = m
			a.inspect.thumb = thumb
			if m.IsPlaylist {
				a.inspect.checked = make([]bool, len(m.Entries))
				for i := range a.inspect.checked {
					a.inspect.checked[i] = true
				}
			} else {
				a.buildFormatOptions(m)
			}
		})
	}()
}

func (a *App) buildFormatOptions(m *media.Media) {
	fs := append([]media.Format(nil), m.Formats...)
	sort.SliceStable(fs, func(i, j int) bool {
		x, y := fs[i], fs[j]
		if x.HasVideo() != y.HasVideo() {
			return x.HasVideo()
		}
		if x.Height != y.Height {
			return x.Height > y.Height
		}
		return x.TBR > y.TBR
	})
	opts := []string{"Automatic (by quality)"}
	fmap := map[string]string{"Automatic (by quality)": ""}
	for _, f := range fs {
		parts := []string{f.ID}
		if f.HasVideo() {
			res := f.Resolution()
			if f.FPS > 30 {
				res += fmt.Sprintf("%.0f", f.FPS)
			}
			parts = append(parts, res)
		} else {
			parts = append(parts, "audio")
		}
		if f.Ext != "" {
			parts = append(parts, f.Ext)
		}
		if f.Size > 0 {
			parts = append(parts, dui.Bytes(f.Size))
		} else if f.TBR > 0 {
			parts = append(parts, fmt.Sprintf("%dk", int(f.TBR+0.5)))
		}
		if f.Note != "" {
			parts = append(parts, f.Note)
		}
		label := strings.Join(parts, " · ")
		opts = append(opts, label)
		fmap[label] = f.ID
	}
	a.inspect.formatOpt = opts
	a.inspect.formatMap = fmap
	a.inspect.formatSel = opts[0]
}

func (a *App) inspectModal(c *ui.Context) {
	t := c.Theme()
	m := ui.Modal(c, &a.inspect.open, func() {
		ui.Column(c).Width(560).Gap(12).Children(func() {
			ui.Row(c).AlignItems(ui.Center).Children(func() {
				ui.Text(c, "Inspect & Download").FontSize(16).Bold().Grow(1)
				if a.iconButton(c, "insp-x", icClose, "Close") {
					a.closeInspect()
				}
			})

			switch {
			case a.inspect.loading:
				ui.Row(c).Gap(10).Padding(24, 8).Center().Children(func() {
					ui.Spinner(c)
					ui.Text(c, "Inspecting "+shortLink(a.inspect.url)+"…").SingleLine().TextColor(t.TextMuted)
				})
				ui.Row(c).Justify(ui.End).Children(func() {
					if ui.Button(c.Key("insp-cancel"), "Cancel").Clicked() {
						a.closeInspect()
					}
				})

			case a.inspect.errMsg != "":
				ui.Column(c).Gap(8).Padding(8, 0).Children(func() {
					ui.Text(c, a.inspect.errMsg).TextColor(t.Danger)
					ui.Text(c, a.inspect.url).FontSize(11).TextColor(t.TextMuted).SingleLine()
				})
				ui.Row(c).Gap(8).Justify(ui.End).Children(func() {
					if ui.Button(c.Key("insp-close"), "Close").Clicked() {
						a.closeInspect()
					}
					if ui.PrimaryButton(c.Key("insp-retry"), "Try Again").Clicked() {
						a.openInspect(a.inspect.url)
					}
				})

			case a.inspect.media != nil:
				a.inspectLoadedView(c)
			}
		})
	})
	if m.Dismissed() {
		a.closeInspect()
	}
}

func (a *App) inspectLoadedView(c *ui.Context) {
	t := c.Theme()
	med := a.inspect.media

	// Header card with thumbnail + metadata.
	ui.Row(c).Gap(12).AlignItems(ui.Center).Padding(10).Radius(8).Background(t.Surface).Children(func() {
		ui.Box(c).Size(112, 63).Radius(6).Clip().Background(t.Background).Center().Children(func() {
			if a.inspect.thumb != nil {
				ui.Image(c, a.inspect.thumb).Size(112, 63).Fit(ui.Cover)
			} else {
				ui.Icon(c, icFilm).FontSize(22).TextColor(t.TextMuted)
			}
		})
		ui.Column(c).Grow(1).MinWidth(0).Gap(3).Children(func() {
			ui.Text(c, med.Title).SingleLine().Bold()
			var meta []string
			if med.Site != "" {
				meta = append(meta, med.Site)
			}
			if med.Author != "" {
				meta = append(meta, med.Author)
			}
			if med.IsLive {
				meta = append(meta, "LIVE")
			} else if med.Duration > 0 {
				meta = append(meta, dui.Clock(med.Duration))
			}
			if med.IsPlaylist {
				meta = append(meta, fmt.Sprintf("%d items", len(med.Entries)))
			}
			ui.Text(c, strings.Join(meta, " · ")).SingleLine().FontSize(12).TextColor(t.TextMuted)
			if med.Description != "" {
				desc := strings.ReplaceAll(strings.TrimSpace(med.Description), "\n", " ")
				ui.Text(c, desc).SingleLine().FontSize(11).TextColor(t.TextMuted)
			}
		})
	})

	if med.IsPlaylist {
		a.inspectPlaylistBody(c, med)
		return
	}
	a.inspectSingleBody(c, med)
}

func (a *App) inspectPlaylistBody(c *ui.Context, med *media.Media) {
	t := c.Theme()
	selectedCount := 0
	for _, b := range a.inspect.checked {
		if b {
			selectedCount++
		}
	}

	ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
		ui.SearchField(c.Key("pl-filter"), &a.inspect.filter).Placeholder("Filter items…").Grow(1)
		if ui.Button(c.Key("pl-all"), "All").Clicked() {
			for i := range a.inspect.checked {
				a.inspect.checked[i] = true
			}
		}
		if ui.Button(c.Key("pl-none"), "None").Clicked() {
			for i := range a.inspect.checked {
				a.inspect.checked[i] = false
			}
		}
	})

	q := strings.ToLower(strings.TrimSpace(a.inspect.filter))
	ui.Scroll(c.Key("pl-scroll")).Height(240).Border(1, t.Border).Radius(8).Children(func() {
		ui.Column(c).Padding(6).Gap(2).Children(func() {
			for i, e := range med.Entries {
				label := fmt.Sprintf("%d. %s", i+1, firstNonEmpty(e.Title, e.URL))
				if q != "" && !strings.Contains(strings.ToLower(label), q) {
					continue
				}
				if e.Duration > 0 {
					label += " (" + dui.Clock(e.Duration) + ")"
				}
				ui.Row(c.Key(fmt.Sprintf("pl-%d", i))).Padding(4, 6).AlignItems(ui.Center).Children(func() {
					ui.Checkbox(c.Key("cb"), &a.inspect.checked[i], label)
				})
			}
		})
	})

	ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
		mediaLabel := "Video · " + qualityLabel(a.inspect.quality)
		if a.inspect.audioIdx == 1 {
			mediaLabel = "Audio"
		}
		ui.PopoverMenuButton(c.Key("insp-media"), mediaLabel, func(m *ui.Menu) {
			m.Item("Video").Disabled(true)
			for _, q := range qualities {
				if m.Item(qualityLabel(q)).Radio(a.inspect.audioIdx == 0 && a.inspect.quality == q).Chosen() {
					a.inspect.audioIdx = 0
					a.inspect.quality = q
				}
			}
			m.Separator()
			m.Item("Audio").Disabled(true)
			if m.Item("Audio only").Radio(a.inspect.audioIdx == 1).Chosen() {
				a.inspect.audioIdx = 1
			}
		}).Disabled(a.inspect.subsOnly)
		ui.Checkbox(c.Key("insp-subsonly"), &a.inspect.subsOnly, "Subtitles only (."+a.subFormat()+")")
		ui.Row(c).Grow(1)
		if ui.Button(c.Key("insp-cancel2"), "Cancel").Clicked() {
			a.closeInspect()
		}
		dlLabel := fmt.Sprintf("Download (%d)", selectedCount)
		if ui.PrimaryButton(c.Key("insp-dl-pl"), dlLabel).Disabled(selectedCount == 0).Clicked() {
			var idxs []string
			for i, ok := range a.inspect.checked {
				if ok {
					idxs = append(idxs, strconv.Itoa(i+1))
				}
			}
			opts := core.Options{
				Audio:     a.inspect.audioIdx == 1,
				SubsOnly:  a.inspect.subsOnly,
				Quality:   a.inspect.quality,
				Items:     strings.Join(idxs, ","),
				SubLangs:  strings.TrimSpace(a.inspect.subs),
				SubFormat: a.subFormat(),
				SubFiles:  a.inspect.subFiles,
				Source:    "app",
			}
			if opts.Quality == "best" {
				opts.Quality = ""
			}
			u := a.inspect.url
			a.closeInspect()
			a.link = ""
			a.startWithOptions(u, opts, nil)
			a.page = "downloads"
		}
	})
}

func (a *App) inspectSingleBody(c *ui.Context, med *media.Media) {
	t := c.Theme()
	ui.Form(c, func() {
		if !a.inspect.subsOnly {
			ui.Field(c, "Format", func() {
				ui.Select(c.Key("insp-fmt"), &a.inspect.formatSel, a.inspect.formatOpt).Grow(1)
			})
			specific := a.inspect.formatMap[a.inspect.formatSel] != ""
			if !specific {
				ui.Field(c, "Quality", func() {
					mediaLabel := "Video · " + qualityLabel(a.inspect.quality)
					if a.inspect.audioIdx == 1 {
						mediaLabel = "Audio"
					}
					ui.PopoverMenuButton(c.Key("insp-media"), mediaLabel, func(m *ui.Menu) {
						m.Item("Video").Disabled(true)
						for _, q := range qualities {
							if m.Item(qualityLabel(q)).Radio(a.inspect.audioIdx == 0 && a.inspect.quality == q).Chosen() {
								a.inspect.audioIdx = 0
								a.inspect.quality = q
							}
						}
						m.Separator()
						m.Item("Audio").Disabled(true)
						if m.Item("Audio only").Radio(a.inspect.audioIdx == 1).Chosen() {
							a.inspect.audioIdx = 1
						}
					})
				})
			}
			ui.Field(c, "Convert to", func() {
				toOpts := []string{"auto", "mp4", "mkv", "mov", "webm", "m4a", "mp3", "opus", "flac", "wav"}
				ui.Select(c.Key("insp-to"), &a.inspect.to, toOpts).Width(120)
			})
			if !med.IsLive {
				ui.Field(c, "Section", func() {
					ui.TextInput(c.Key("insp-sec"), &a.inspect.section).Placeholder("e.g. 0:30-1:45 or 1:00-")
				})
			}
		}
		if len(med.Subtitles) > 0 || a.inspect.subsOnly {
			ui.Field(c, "Subtitles (."+a.subFormat()+")", func() {
				ui.Column(c).Gap(6).Children(func() {
					ui.TextInput(c.Key("insp-subs"), &a.inspect.subs).Placeholder("e.g. en,de, all, or auto")
					tracks := uniqueSubTracks(med.Subtitles)
					if len(tracks) > 0 {
						var langs []string
						for _, tr := range tracks {
							l := tr.Lang
							if tr.Auto {
								l += " (auto)"
							}
							langs = append(langs, l)
							if len(langs) >= 10 {
								break
							}
						}
						ui.Text(c, "Available: "+strings.Join(langs, ", ")).FontSize(11).TextColor(t.TextMuted).SingleLine()
						ui.Row(c).Gap(4).Wrap().Children(func() {
							max := len(tracks)
							if max > 8 {
								max = 8
							}
							for i := 0; i < max; i++ {
								tr := tracks[i]
								lbl := tr.Lang
								if tr.Auto {
									lbl += " (auto)"
								}
								if hasSubLang(a.inspect.subs, tr.Lang) {
									if ui.PrimaryButton(c.Key(fmt.Sprintf("insp-sub-%d", i)), lbl).Clicked() {
										a.inspect.subs = toggleSubLang(a.inspect.subs, tr.Lang)
									}
								} else {
									if ui.Button(c.Key(fmt.Sprintf("insp-sub-%d", i)), lbl).Clicked() {
										a.inspect.subs = toggleSubLang(a.inspect.subs, tr.Lang)
									}
								}
							}
							if hasSubLang(a.inspect.subs, "all") {
								if ui.PrimaryButton(c.Key("insp-sub-all"), "all").Clicked() {
									a.inspect.subs = toggleSubLang(a.inspect.subs, "all")
								}
							} else {
								if ui.Button(c.Key("insp-sub-all"), "all").Clicked() {
									a.inspect.subs = toggleSubLang(a.inspect.subs, "all")
								}
							}
						})
					} else if a.inspect.subsOnly {
						ui.Text(c, "This link reported no subtitle tracks.").FontSize(11).TextColor(t.TextMuted)
					}
					ui.Row(c).Gap(12).AlignItems(ui.Center).Children(func() {
						ui.Checkbox(c.Key("insp-subsonly"), &a.inspect.subsOnly, "Subtitles only (no video)")
						if !a.inspect.subsOnly && a.inspect.audioIdx == 0 && a.settings.EmbedSubs {
							ui.Checkbox(c.Key("insp-subfiles"), &a.inspect.subFiles, "Save beside video")
						}
					})
				})
			})
		}
		if !a.inspect.subsOnly && med.Site == "YouTube" && !med.IsLive {
			ui.Field(c, "Sponsors", func() {
				ui.Select(c.Key("insp-sp"), &a.inspect.sponsors, []string{"keep", "mark", "remove"}).Width(120)
			})
		}
	})

	ui.Row(c).Gap(8).Justify(ui.End).Children(func() {
		if ui.Button(c.Key("insp-cancel3"), "Cancel").Clicked() {
			a.closeInspect()
		}
		if ui.PrimaryButton(c.Key("insp-dl"), "Download").Clicked() {
			fid := a.inspect.formatMap[a.inspect.formatSel]
			if a.inspect.subsOnly {
				fid = ""
			}
			// If a video-only format is picked and audio tracks exist, pair best audio automatically if FFmpeg is present.
			if fid != "" && a.ffPath != "" {
				var picked *media.Format
				for i := range med.Formats {
					if med.Formats[i].ID == fid {
						picked = &med.Formats[i]
						break
					}
				}
				if picked != nil && picked.HasVideo() && !picked.HasAudio() {
					for _, f := range med.Formats {
						if !f.HasVideo() && f.HasAudio() {
							fid += "+" + f.ID
							break
						}
					}
				}
			}
			opts := core.Options{
				Audio:     a.inspect.audioIdx == 1,
				SubsOnly:  a.inspect.subsOnly,
				Quality:   a.inspect.quality,
				Formats:   fid,
				Section:   strings.TrimSpace(a.inspect.section),
				SubLangs:  strings.TrimSpace(a.inspect.subs),
				SubFormat: a.subFormat(),
				SubFiles:  a.inspect.subFiles,
				Source:    "app",
			}
			if opts.Quality == "best" {
				opts.Quality = ""
			}
			if a.inspect.to != "" && a.inspect.to != "auto" {
				opts.To = a.inspect.to
			}
			switch a.inspect.sponsors {
			case "remove":
				opts.SponsorsRemove = "default"
			case "mark":
				opts.SponsorsMark = "default"
			}
			u := a.inspect.url
			a.closeInspect()
			a.link = ""
			a.schedulePeek("")
			a.startWithOptions(u, opts, nil)
			a.page = "downloads"
		}
	})
}

func uniqueSubTracks(subs []media.Subtitle) []media.Subtitle {
	var written, auto []media.Subtitle
	seen := map[string]bool{}
	for _, s := range subs {
		if !s.Auto && !seen[strings.ToLower(s.Lang)] {
			seen[strings.ToLower(s.Lang)] = true
			written = append(written, s)
		}
	}
	for _, s := range subs {
		if s.Auto && !seen[strings.ToLower(s.Lang)] {
			seen[strings.ToLower(s.Lang)] = true
			auto = append(auto, s)
		}
	}
	return append(written, auto...)
}

func hasSubLang(cur, lang string) bool {
	want := strings.ToLower(strings.TrimSpace(lang))
	for _, p := range strings.Split(cur, ",") {
		if strings.ToLower(strings.TrimSpace(p)) == want {
			return true
		}
	}
	return false
}

func toggleSubLang(cur, lang string) string {
	lang = strings.TrimSpace(lang)
	if strings.EqualFold(lang, "all") || strings.EqualFold(lang, "auto") {
		if hasSubLang(cur, lang) {
			return ""
		}
		return lang
	}
	var out []string
	removed := false
	for _, p := range strings.Split(cur, ",") {
		p = strings.TrimSpace(p)
		if p == "" || strings.EqualFold(p, "all") || strings.EqualFold(p, "auto") {
			continue
		}
		if strings.EqualFold(p, lang) {
			removed = true
			continue
		}
		out = append(out, p)
	}
	if !removed {
		out = append(out, lang)
	}
	return strings.Join(out, ",")
}
