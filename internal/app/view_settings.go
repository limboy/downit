package app

import (
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/egoist/mygo/ui"

	"downit/internal/config"
	"downit/internal/ff"
	"downit/internal/netx"
)

func pageTitle(c *ui.Context, title, subtitle string) {
	t := c.Theme()
	ui.Column(c).Gap(2).Padding(16, 20, 12, 20).BorderWidth(0, 0, 1, 0).BorderColor(t.Border).DragWindow().Children(func() {
		ui.Text(c, title).FontSize(18).Bold()
		if subtitle != "" {
			ui.Text(c, subtitle).FontSize(12).TextColor(t.TextMuted)
		}
	})
}

func (a *App) settingsView(c *ui.Context) {
	t := c.Theme()
	s := a.settings
	changed := false
	pageTitle(c, "Settings", "Shared with the downit command; kept in "+config.Dir())

	ui.Scroll(c.Key("settings")).Grow(1).Children(func() {
		ui.Column(c).Padding(20, 24).Gap(22).MaxWidth(680).Children(func() {
			// Helper to draw a grouped System-Settings-style card with row dividers.
			section := func(title, footer string, rows ...func()) {
				ui.Column(c).Gap(8).Children(func() {
					ui.Text(c, title).FontSize(13).Bold().Padding(0, 4)
					ui.Column(c).Background(t.Surface).Radius(10).Clip().Children(func() {
						for i, r := range rows {
							if i > 0 {
								ui.Box(c).Height(1).Margin(0, 14).Background(t.Border)
							}
							r()
						}
					})
					if footer != "" {
						ui.Text(c, footer).FontSize(12).TextColor(t.TextMuted).Padding(0, 4)
					}
				})
			}

			row := func(title, desc string, control func()) {
				ui.Row(c).Padding(11, 14).Gap(16).AlignItems(ui.Center).Children(func() {
					ui.Column(c).Grow(1).MinWidth(0).Gap(2).Children(func() {
						ui.Text(c, title)
						if desc != "" {
							ui.Text(c, desc).FontSize(12).TextColor(t.TextMuted)
						}
					})
					control()
				})
			}

			sw := func(key, title, desc string, v *bool) func() {
				return func() {
					row(title, desc, func() {
						changed = ui.Switch(c.Key(key), v).Label(title).Changed() || changed
					})
				}
			}

			sel := func(key, title, desc string, v *string, opts []string, w float32) func() {
				return func() {
					row(title, desc, func() {
						changed = ui.Select(c.Key(key), v, opts).Label(title).Width(w).Changed() || changed
					})
				}
			}

			inp := func(key, title, desc, placeholder string, v *string, w float32) func() {
				return func() {
					row(title, desc, func() {
						changed = ui.TextInput(c.Key(key), v).Placeholder(placeholder).Label(title).Width(w).Changed() || changed
					})
				}
			}

			section("Saving", "",
				func() {
					row("Save to", s.Folder, func() {
						if ui.Button(c.Key("folder"), "Choose…").Clicked() {
							a.chooseFolder()
						}
					})
				},
				inp("name", "File name", "{title} {site} {author} {quality} {date} {id} {playlist} {index} — / makes folders", "{title}", &s.Name, 210),
				sw("sf", "A folder for each site", "Organize downloads into subfolders named after the site.", &s.SiteFolders),
				sw("pf", "A folder for each playlist", "Put playlist and channel items inside their own subfolder.", &s.PlaylistFolders),
				sw("ms", "Folders for Plex, Jellyfin, Emby and Kodi", "Lay out folders and .nfo files for media servers.", &s.MediaServer),
			)

			section("When Downloading", "",
				sw("skip", "Skip what's already downloaded", "A link whose file is still there doesn't download twice. Download Again still does.", &s.SkipExisting),
				sw("clip", "Offer copied links", "When you come back to Downit with a link copied.", &s.OfferClipboard),
				sw("awake", "Keep the computer awake", "Until the downloads finish; the display may still sleep.", &s.KeepAwake),
			)

			section("Formats & Metadata", "",
				sel("as", "Download as", "", &s.DownloadAs, []string{"video", "audio"}, 120),
				sel("q", "Quality", "Highest resolution picked when Video is selected.", &s.Quality, qualities, 120),
				sel("vf", "Video format", "", &s.VideoFormat, []string{"mp4", "mkv", "mov", "webm"}, 120),
				sel("af", "Audio format", "", &s.AudioFormat, []string{"m4a", "mp3", "opus", "flac", "wav"}, 120),
				sw("h264", "Prefer H.264 and AAC", "Prefer codecs that play everywhere without re-encoding.", &s.PreferH264),
				sw("meta", "Write title, artist and artwork into files", "Embed tags and cover art into finished files.", &s.Metadata),
				sw("thumb", "Save the thumbnail beside the file", "", &s.Thumbnail),
				sw("date", "Date files when they were published", "Set each file's modified time to its publish date.", &s.DateFiles),
				sel("sp", "Sponsors in YouTube videos", "SponsorBlock segments can be kept, marked as chapters, or cut out.", &s.Sponsors, []string{"keep", "mark", "remove"}, 120),
				inp("subs", "Subtitles", "Languages to download, e.g. en,de or all.", "none", &s.Subs, 180),
				sel("subfmt", "Subtitle format", "Format for saved subtitle files.", &s.SubFormat, []string{"srt", "vtt"}, 120),
				sw("esubs", "Put subtitles inside videos", "Embed subtitle tracks into the video instead of saving separate files.", &s.EmbedSubs),
			)

			section("Network & Sign-ins",
				"A Netscape cookies.txt file from a browser extension signs downloads in for sites that need an account.",
				func() {
					v := strconv.Itoa(s.Downloads)
					row("Downloads at once", "", func() {
						if ui.Select(c.Key("dl"), &v, []string{"1", "2", "3", "4", "6", "8"}).Label("Downloads at once").Width(96).Changed() {
							s.Downloads, _ = strconv.Atoi(v)
							changed = true
						}
					})
				},
				func() {
					v := strconv.Itoa(s.Connections)
					row("Connections per download", "", func() {
						if ui.Select(c.Key("conn"), &v, []string{"1", "2", "4", "8", "16"}).Label("Connections per download").Width(96).Changed() {
							s.Connections, _ = strconv.Atoi(v)
							changed = true
						}
					})
				},
				func() {
					desc := "Bandwidth cap across downloads, e.g. 2M or 500K."
					if a.rateErr != "" {
						desc = a.rateErr
					}
					row("Speed limit", desc, func() {
						if ui.TextInput(c.Key("rate"), &s.Rate).Placeholder("none").Label("Speed limit").Width(160).Changed() {
							if _, err := netx.ParseRate(s.Rate); err != nil {
								a.rateErr = err.Error()
							} else {
								a.rateErr = ""
								changed = true
							}
						}
					})
				},
				func() {
					desc := "Leave empty for the system proxy, e.g. socks5://127.0.0.1:1080."
					if a.proxyErr != "" {
						desc = a.proxyErr
					}
					row("Proxy", desc, func() {
						if ui.TextInput(c.Key("proxy"), &s.Proxy).Placeholder("system proxy").Label("Proxy").Width(210).Changed() {
							p := strings.TrimSpace(s.Proxy)
							if p == "" {
								a.proxyErr = ""
								changed = true
							} else if pu, err := url.Parse(p); err != nil || pu.Host == "" {
								a.proxyErr = "Use a URL like socks5://127.0.0.1:1080"
							} else {
								a.proxyErr = ""
								changed = true
							}
						}
					})
				},
				sw("bc", "Use sign-ins from the built-in browser", "Share cookies from sites you sign into in the Browser tab.", &s.BrowserCookies),
				func() {
					desc := "No cookie file"
					if s.Cookies != "" {
						desc = s.Cookies
					}
					if a.cookieErr != "" {
						desc = a.cookieErr
					}
					row("Cookie file", desc, func() {
						ui.Row(c).Gap(6).AlignItems(ui.Center).Children(func() {
							if s.Cookies != "" && ui.Button(c.Key("nocookies"), "Clear").Clicked() {
								s.Cookies = ""
								a.cookieErr = ""
								changed = true
							}
							if ui.Button(c.Key("cookies"), "Choose…").Clicked() {
								a.chooseCookies()
							}
						})
					})
				},
			)

			section("Conversion", "",
				func() {
					switch {
					case a.ffBusy:
						row("FFmpeg", "Downloading FFmpeg…", func() {
							ui.Progress(c, a.ffProgress).Label("Downloading FFmpeg").Width(160)
						})
					case a.ffPath == "":
						desc := "Needed to join video and sound, convert, cut and remove sponsors."
						if a.ffErr != "" {
							desc = a.ffErr
						}
						row("FFmpeg", desc, func() {
							if ui.PrimaryButton(c.Key("ffi"), "Install FFmpeg").Clicked() {
								a.installFFmpeg()
							}
						})
					default:
						whose := "your system's"
						if a.ffPath == ff.Installed() {
							whose = "Downit's own"
						}
						desc := fmt.Sprintf("FFmpeg %s (%s) · %s", a.ffVersion, whose, a.ffPath)
						if a.ffErr != "" {
							desc = a.ffErr
						}
						row("FFmpeg", desc, func() {
							if a.ffPath == ff.Installed() && ui.Button(c.Key("ffr"), "Remove").Clicked() {
								ff.Remove()
								a.refreshFFmpeg()
							}
						})
					}
				},
			)
		})
	})

	if changed {
		a.saveSettings()
	}
}

// ---- subscriptions -----------------------------------------------------------------------

func (a *App) subsView(c *ui.Context) {
	t := c.Theme()
	sub := "New videos of the channels and playlists you follow download by themselves, every hour while Downit is open."
	if !a.lastCheck.IsZero() {
		sub += " Last checked " + a.lastCheck.Format("15:04") + "."
	}
	pageTitle(c, "Subscriptions", sub)
	ui.Row(c).Gap(8).Padding(12, 20).AlignItems(ui.Center).BorderWidth(0, 0, 1, 0).BorderColor(t.Border).Children(func() {
		in := ui.TextInput(c.Key("sublink"), &a.subLink).Placeholder("A channel or playlist link").Label("Subscribe to").Grow(1).Disabled(a.subBusy)
		ui.Row(c).Gap(6).AlignItems(ui.Center).Children(func() {
			ui.Text(c, "Audio").FontSize(12).TextColor(t.TextMuted)
			ui.Switch(c.Key("subaudio"), &a.subAudio).Label("Download as audio")
		})
		if ui.PrimaryButton(c.Key("subgo"), "Subscribe").Disabled(a.subBusy || len(links(a.subLink)) == 0).Clicked() || (in.Submitted() && len(links(a.subLink)) > 0) {
			a.subscribe(links(a.subLink)[0], a.subAudio)
		}
		if a.subBusy {
			ui.Spinner(c)
		}
	})
	ui.Scroll(c.Key("sublist")).Grow(1).Children(func() {
		if len(a.subs) == 0 {
			ui.Column(c).Center().Gap(8).Padding(48).Children(func() {
				ui.Icon(c, icSubs).FontSize(36).TextColor(t.TextMuted)
				ui.Text(c, "No subscriptions yet").FontSize(16).Bold()
				ui.Text(c, "What a channel has when you subscribe counts as seen; only what comes after downloads.").TextColor(t.TextMuted).TextAlign(ui.Center).MaxWidth(420)
			})
			return
		}
		for i, s := range a.subs {
			i, s := i, s
			ui.Row(c.Key(s.URL)).Gap(12).Padding(10, 20).AlignItems(ui.Center).BorderWidth(0, 0, 1, 0).BorderColor(t.Border).Children(func() {
				ic := icFilm
				if s.Audio {
					ic = icMusic
				}
				ui.Icon(c, ic).FontSize(18).TextColor(t.TextMuted)
				ui.Column(c).Grow(1).MinWidth(0).Gap(2).Children(func() {
					ui.Text(c, firstNonEmpty(s.Title, s.URL)).SingleLine().Bold()
					checked := "not checked yet"
					if !s.LastChecked.IsZero() {
						checked = "checked " + ago(s.LastChecked)
					}
					ui.Text(c, fmt.Sprintf("%s · %d seen · %s", firstNonEmpty(s.Site, shortLink(s.URL)), len(s.Seen), checked)).SingleLine().FontSize(12).TextColor(t.TextMuted)
				})
				if a.iconButton(c, "unsub", icClose, "Unsubscribe (files stay)") {
					a.unsubscribe(i)
				}
			})
		}
	})
	if len(a.subs) > 0 {
		ui.Row(c).Gap(8).Padding(8, 20).AlignItems(ui.Center).BorderWidth(1, 0, 0, 0).BorderColor(t.Border).Children(func() {
			ui.Text(c, fmt.Sprintf("%d subscriptions", len(a.subs))).FontSize(12).TextColor(t.TextMuted).Grow(1)
			if a.checking {
				ui.Spinner(c)
			}
			if ui.Button(c.Key("check"), "Check Now").Disabled(a.checking).Clicked() {
				a.ensureSem()
				a.checkSubs()
				a.page = "downloads"
			}
		})
	}
}

func (a *App) ensureSem() {
	if a.sem == nil || a.semSize != a.settings.Downloads {
		a.semSize = max(1, a.settings.Downloads)
		a.sem = make(chan struct{}, a.semSize)
	}
}

func firstNonEmpty(v ...string) string {
	for _, s := range v {
		if s != "" {
			return s
		}
	}
	return ""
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
