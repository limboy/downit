package app

import (
	"context"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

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
	qualities []inspectChoice // what this link offers, best first
	formats   []inspectChoice // every exact format, by ID
	formatID  string          // an exact format, or "" to go by quality
	to        string
	trimFrom  string
	trimTo    string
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
		open:     true,
		url:      target,
		loading:  true,
		cancel:   cancel,
		audioIdx: a.audioIdx,
		quality:  a.quality,
		to:       "auto",
		subs:     a.subLangs,
		subsOnly: a.subsOnly,
		subFiles: a.subFiles,
		sponsors: a.settings.Sponsors,
	}
	if a.inspect.sponsors == "" {
		a.inspect.sponsors = "keep"
	}

	s := *a.settings
	client := a.client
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
			if data, gerr := client.get(m.Thumbnail); gerr == nil {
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
	a.inspect.formats = nil
	a.inspect.formatID = ""
	hasVideo, hasAudio := false, false
	for _, f := range fs {
		hasVideo = hasVideo || f.HasVideo()
		hasAudio = hasAudio || f.HasAudio()
		var parts []string
		if f.HasVideo() {
			res := f.Resolution()
			if f.FPS > 30 {
				res += fmt.Sprintf(" %.0ffps", f.FPS)
			}
			parts = append(parts, res)
		} else {
			parts = append(parts, "Audio")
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
		parts = append(parts, f.ID)
		a.inspect.formats = append(a.inspect.formats, inspectChoice{f.ID, strings.Join(parts, " · ")})
	}

	a.inspect.qualities, a.inspect.quality = offeredQualities(fs, a.inspect.quality)
	if !hasVideo && hasAudio {
		a.inspect.audioIdx = 1
	} else if !hasAudio {
		a.inspect.audioIdx = 0
	}
}

// inspectChoice is a value and how a menu shows it.
type inspectChoice struct{ value, label string }

// offeredQualities lists the quality presets that lead to different videos
// among fs, and the one of them that does what cur would.
func offeredQualities(fs []media.Format, cur string) ([]inspectChoice, string) {
	var heights []int
	unknown := false
	for _, f := range fs {
		if f.HasVideo() {
			unknown = unknown || f.Height == 0
			heights = append(heights, f.Height)
		}
	}
	if len(heights) == 0 {
		return nil, cur
	}
	if unknown {
		// Without heights there's no telling the presets apart: offer them all.
		var out []inspectChoice
		for _, q := range qualities {
			out = append(out, inspectChoice{q, qualityLabel(q)})
		}
		return out, cur
	}
	// The tallest video a preset allows, else the smallest there is, as
	// media.Select picks.
	pick := func(q string) int {
		limit, _ := strconv.Atoi(q)
		best, least := 0, heights[0]
		for _, h := range heights {
			least = min(least, h)
			if limit == 0 || h <= limit {
				best = max(best, h)
			}
		}
		if best == 0 {
			return least
		}
		return best
	}
	top := pick("best")
	out := []inspectChoice{{"best", fmt.Sprintf("Best (%dp)", top)}}
	chosen, last, want := "best", top, pick(cur)
	for _, q := range qualities[1:] {
		h := pick(q)
		if h == last {
			continue
		}
		last = h
		out = append(out, inspectChoice{q, qualityLabel(strconv.Itoa(h))})
		if h == want {
			chosen = q
		}
	}
	return out, chosen
}

// qualityText is what the button of the quality menu shows.
func (st *inspectState) qualityText() string {
	if st.formatID != "" {
		return choiceLabel(st.formats, st.formatID)
	}
	if st.audioIdx == 1 {
		return "Audio only"
	}
	return "Video · " + choiceLabel(st.qualities, st.quality)
}

func choiceLabel(cs []inspectChoice, value string) string {
	for _, ch := range cs {
		if ch.value == value {
			return ch.label
		}
	}
	return qualityLabel(value)
}

// choiceSelect is a drop-down showing the labels of cs. A value that isn't
// among them becomes the first.
func choiceSelect(c *ui.Context, value *string, cs []inspectChoice) ui.Element {
	labels := make([]string, len(cs))
	sel := cs[0].label
	for i, ch := range cs {
		labels[i] = ch.label
		if ch.value == *value {
			sel = ch.label
		}
	}
	e := ui.Select(c, &sel, labels)
	for _, ch := range cs {
		if ch.label == sel {
			*value = ch.value
		}
	}
	return e
}

// saveAsChoices are the file types to save as; the first follows the settings.
func (a *App) saveAsChoices(med *media.Media) []inspectChoice {
	audio := a.inspect.audioIdx == 1
	for _, f := range med.Formats {
		if a.inspect.formatID != "" && f.ID == a.inspect.formatID {
			audio = !f.HasVideo()
		}
	}
	def := firstNonEmpty(a.settings.VideoFormat, "mp4")
	if audio {
		def = firstNonEmpty(a.settings.AudioFormat, "m4a")
	}
	out := []inspectChoice{{"auto", "Automatic (" + strings.ToUpper(def) + ")"}}
	if !audio {
		for _, f := range []string{"mp4", "mkv", "mov", "webm"} {
			out = append(out, inspectChoice{f, strings.ToUpper(f)})
		}
	}
	for _, f := range []string{"m4a", "mp3", "opus", "flac", "wav"} {
		label := strings.ToUpper(f)
		if !audio {
			label += " (audio only)"
		}
		out = append(out, inspectChoice{f, label})
	}
	return out
}

// trim is the part to keep as core.Options.Section takes it, "" for all of
// it, and what's wrong with the start and the end typed.
func (st *inspectState) trim(duration float64) (section, fromErr, toErr string) {
	from, to := strings.TrimSpace(st.trimFrom), strings.TrimSpace(st.trimTo)
	if from == "" && to == "" {
		return "", "", ""
	}
	start, err := core.ParseTime(from)
	if err != nil {
		return "", "Write it like 0:30 or 1:02:03", ""
	}
	end, err := core.ParseTime(to)
	if err != nil {
		return "", "", "Write it like 1:45 or 1:02:03"
	}
	if duration > 0 && start >= duration {
		return "", "The video ends at " + dui.Clock(duration), ""
	}
	if to != "" && end <= start {
		return "", "", "The end has to come after the start"
	}
	return from + "-" + to, "", ""
}

// extraDescription is what a description adds to the title: posts often
// have their text as both.
func extraDescription(title, desc string) string {
	title = strings.Join(strings.Fields(title), " ")
	desc = strings.Join(strings.Fields(desc), " ")
	whole := strings.TrimRight(title, " .…")
	cut := strings.HasSuffix(title, "…") || strings.HasSuffix(title, "...")
	if strings.HasPrefix(whole, strings.TrimRight(desc, " .…")) {
		return ""
	}
	rest, ok := strings.CutPrefix(desc, whole)
	if !ok || whole == "" {
		return desc
	}
	if next, _ := utf8.DecodeRuneInString(rest); !cut && (unicode.IsLetter(next) || unicode.IsDigit(next)) {
		return desc // the title only starts the same word
	}
	return strings.TrimLeft(rest, " .…")
}

func (a *App) inspectModal(c *ui.Context) {
	t := c.Theme()
	w, _ := c.Size()
	m := ui.Modal(c, &a.inspect.open, func() {
		ui.Column(c).Width(min(560, w-80)).Gap(12).Children(func() {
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
					ui.Text(c, "Looking at "+shortLink(a.inspect.url)+"…").SingleLine().TextColor(t.TextMuted)
				})
				ui.Row(c).Justify(ui.End).Children(func() {
					if ui.Button(c.Key("insp-cancel"), "Cancel").Clicked() {
						a.closeInspect()
					}
				})

			case a.inspect.errMsg != "":
				msg := friendlyError(a.inspect.errMsg)
				ui.Column(c).Gap(8).Padding(8, 0).Children(func() {
					ui.Text(c, msg).TextColor(t.Danger)
					ui.Text(c, a.inspect.url).FontSize(11).TextColor(t.TextMuted).SingleLine()
				})
				ui.Row(c).Gap(8).Justify(ui.End).Children(func() {
					switch {
					case strings.Contains(msg, "in Settings"):
						if ui.Button(c.Key("insp-settings"), "Open Settings").Clicked() {
							a.closeInspect()
							a.page = "settings"
						}
					case strings.Contains(msg, "Browser tab"):
						if ui.Button(c.Key("insp-browse"), "Open in Browser Tab").Clicked() {
							u := a.inspect.url
							a.closeInspect()
							a.browse(u)
						}
					}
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
			ui.Text(c, med.Title).MaxLines(2).Bold()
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
			if desc := extraDescription(med.Title, med.Description); desc != "" {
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

	q := strings.ToLower(strings.TrimSpace(a.inspect.filter))
	shown := func(i int) bool {
		return q == "" || strings.Contains(strings.ToLower(playlistLabel(i, med.Entries[i])), q)
	}
	// All and None go by the filter, so what's hidden keeps its mark.
	checkShown := func(on bool) {
		for i := range a.inspect.checked {
			if shown(i) {
				a.inspect.checked[i] = on
			}
		}
	}
	ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
		ui.SearchField(c.Key("pl-filter"), &a.inspect.filter).Placeholder("Filter items…").Grow(1)
		if ui.Button(c.Key("pl-all"), "All").Clicked() {
			checkShown(true)
		}
		if ui.Button(c.Key("pl-none"), "None").Clicked() {
			checkShown(false)
		}
	})

	// The list takes what the window has room for.
	_, h := c.Size()
	ui.Scroll(c.Key("pl-scroll")).Height(min(max(h-300, 110), 380)).Border(1, t.Border).Radius(8).Children(func() {
		ui.Column(c).Padding(6).Gap(2).Children(func() {
			for i, e := range med.Entries {
				if !shown(i) {
					continue
				}
				label := playlistLabel(i, e)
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
			u := a.inspect.url
			a.closeInspect()
			a.link = ""
			a.downloadInspected(u, opts)
		}
	})
}

// downloadInspected starts what was chosen in the Inspect window and shows it.
func (a *App) downloadInspected(u string, opts core.Options) {
	if _, started := a.startOnce(u, opts, nil); !started {
		a.toasts = append(a.toasts, startedText(0, 1))
	}
	a.page = "downloads"
}

func playlistLabel(i int, e media.Entry) string {
	return fmt.Sprintf("%d. %s", i+1, firstNonEmpty(e.Title, e.URL))
}

// inspectQualityMenu chooses a quality, sound alone or an exact format.
func (a *App) inspectQualityMenu(c *ui.Context) {
	st := &a.inspect
	ui.PopoverMenuButton(c.Key("insp-media"), st.qualityText(), func(m *ui.Menu) {
		m.MaxWidth(440)
		for _, q := range st.qualities {
			if m.Item("Video · " + q.label).Radio(st.formatID == "" && st.audioIdx == 0 && st.quality == q.value).Chosen() {
				st.formatID, st.audioIdx, st.quality = "", 0, q.value
			}
		}
		if m.Item("Audio only").Radio(st.formatID == "" && st.audioIdx == 1).Chosen() {
			st.formatID, st.audioIdx = "", 1
		}
		if len(st.formats) > 0 {
			m.Separator()
			m.Submenu("Exact format", func(m *ui.Menu) {
				for _, f := range st.formats {
					if m.Item(f.label).ID(f.value).Radio(st.formatID == f.value).Chosen() {
						st.formatID, st.audioIdx = f.value, 0
					}
				}
			})
		}
	}).Justify(ui.SpaceBetween)
}

func (a *App) inspectSingleBody(c *ui.Context, med *media.Media) {
	section, fromErr, toErr := "", "", ""
	if !med.IsLive && !a.inspect.subsOnly {
		section, fromErr, toErr = a.inspect.trim(med.Duration)
	}
	// Two fields side by side, each half of the width.
	half := func(label string, control func()) ui.Element {
		return ui.Field(c, label, control).Grow(1).Basis(0).MinWidth(0)
	}
	// The choices scroll in a small window; the buttons below stay in reach.
	_, h := c.Size()
	ui.Scroll(c.Key("insp-scroll")).MaxHeight(max(h-265, 120)).Children(func() {
		ui.Column(c).Gap(12).Children(func() { a.inspectChoices(c, med, half, fromErr, toErr) })
	})

	ui.Row(c).Gap(8).Justify(ui.End).Children(func() {
		if ui.Button(c.Key("insp-cancel3"), "Cancel").Clicked() {
			a.closeInspect()
		}
		if ui.PrimaryButton(c.Key("insp-dl"), "Download").Disabled(fromErr != "" || toErr != "").Clicked() {
			fid := a.inspect.formatID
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
					best := -1
					for i, f := range med.Formats {
						if !f.HasVideo() && f.HasAudio() && (best < 0 || max(f.ABR, f.TBR) > max(med.Formats[best].ABR, med.Formats[best].TBR)) {
							best = i
						}
					}
					if best >= 0 {
						fid += "+" + med.Formats[best].ID
					}
				}
			}
			opts := core.Options{
				Audio:     a.inspect.audioIdx == 1,
				SubsOnly:  a.inspect.subsOnly,
				Quality:   a.inspect.quality,
				Formats:   fid,
				Section:   section,
				SubLangs:  strings.TrimSpace(a.inspect.subs),
				SubFormat: a.subFormat(),
				SubFiles:  a.inspect.subFiles,
				Source:    "app",
			}
			if a.inspect.to != "" && a.inspect.to != "auto" {
				opts.To = a.inspect.to
			}
			if a.inspect.sponsors != a.settings.Sponsors {
				switch a.inspect.sponsors {
				case "remove":
					opts.SponsorsRemove = "default"
				case "mark":
					opts.SponsorsMark = "default"
				default:
					opts.SponsorsKeep = true
				}
			}
			u := a.inspect.url
			a.closeInspect()
			a.link = ""
			a.schedulePeek("")
			a.downloadInspected(u, opts)
		}
	})
}

// inspectChoices are the fields of a single link: quality, file type, part
// to keep, subtitles and sponsors.
func (a *App) inspectChoices(c *ui.Context, med *media.Media, half func(string, func()) ui.Element, fromErr, toErr string) {
	t := c.Theme()
	if !a.inspect.subsOnly {
		ui.Row(c).Gap(12).AlignItems(ui.Start).Children(func() {
			half("Quality", func() { a.inspectQualityMenu(c) })
			half("Save as", func() {
				choiceSelect(c.Key("insp-to"), &a.inspect.to, a.saveAsChoices(med))
			})
		})
		if !med.IsLive {
			end := "End"
			if med.Duration > 0 {
				end = dui.Clock(med.Duration)
			}
			ui.Row(c).Gap(12).AlignItems(ui.Start).Children(func() {
				half("Trim start", func() {
					ui.TextInput(c.Key("insp-from"), &a.inspect.trimFrom).Placeholder("0:00")
				}).Error(fromErr)
				half("Trim end", func() {
					ui.TextInput(c.Key("insp-until"), &a.inspect.trimTo).Placeholder(end)
				}).Error(toErr)
			})
		}
	}
	if len(med.Subtitles) > 0 || a.inspect.subsOnly {
		ui.Field(c, "Subtitles (."+a.subFormat()+")", func() {
			ui.Column(c).Gap(6).Children(func() {
				ui.TextInput(c.Key("insp-subs"), &a.inspect.subs).Placeholder("e.g. en,de, all, or auto")
				tracks := uniqueSubTracks(med.Subtitles)
				if len(tracks) > 0 {
					if len(tracks) > 8 { // those without a button
						var langs []string
						for _, tr := range tracks[8:] {
							langs = append(langs, tr.Lang)
						}
						ui.Text(c, "Also available: "+strings.Join(langs, ", ")).FontSize(11).TextColor(t.TextMuted).MaxLines(2)
					}
					ui.Row(c).Gap(4).Wrap().Children(func() {
						for i := range min(len(tracks), 8) {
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
			choiceSelect(c.Key("insp-sp"), &a.inspect.sponsors, sponsorChoices)
		})
	}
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
