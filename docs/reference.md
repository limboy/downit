# Downit reference

The details behind the [README](../README.md): sites, commands, flags, events and settings.

## Sites

Built in: **YouTube** (videos, Shorts, live, playlists, channels), **Vimeo**
(including unlisted links), **X**, **TikTok**, **Threads**, **Reddit**, **Twitch**
(live, clips, VODs), **Kick**, **SoundCloud**, **Dailymotion**, **Streamable**,
**Odysee**, **Bandcamp**, **Bilibili** (videos and bangumi), **Internet Archive**,
**Bluesky**, **PeerTube**, plus direct media links, HLS playlists (`.m3u8`),
DASH manifests (`.mpd`), and pages that show their video plainly
(TED, Pinterest, Imgur and Loom work this way). `downit sites` lists them.

Not supported signed out: Instagram and Facebook show nothing to signed-out
visitors from a plain HTTP client, and Rumble sits behind a browser check.
DRM-protected media can't be downloaded; Vimeo applies DRM to many public videos
for signed-out viewers. A Netscape cookie file (`--cookies FILE`, or
`downit settings cookies FILE`) signs requests in.

## Commands

| Command | |
|---|---|
| `downit` / `downit open` | open the desktop app window |
| `downit browse [url]` | open the app's built-in browser |
| `downit <url>…` / `downit get <url>…` | download one or more links |
| `downit info <url>` | title, qualities, subtitles, playlist items |
| `downit formats <url>` | formats a link offers, for `-f` |
| `downit list` | downloads so far (`--failed`, `--clear`, `-n N`) |
| `downit subs [add\|remove\|check]` | subscriptions to channels and playlists |
| `downit settings [key [value]]` | show or change settings; `settings reset [key]` |
| `downit sites` | sites with their own extractors |
| `downit ffmpeg [install\|remove]` | the FFmpeg that converts |
| `downit mcp` | serve AI agents over MCP on stdio |

`downit get` flags: `-o DIR`, `-a`, `-q best|2160|…|360`, `-f IDS`, `--to FORMAT`,
`-i FILE|-`, `--items 1,3,5-7`, `--section 1:00-2:30`, `--subs en,de|all|auto`,
`--subs-only`, `--sub-files`, `--sub-format vtt|srt`,
`--sponsors-remove default`, `--sponsors-mark …`, `--name TEMPLATE`, `--cookies FILE`,
`--no-cookies`, `--rate 2M`, `--proxy URL`, `--force`, `--media-server`, `--json`, `--quiet`.
Flags can go before or after links.

### Output for scripts

`--json` prints one event per line:

```
{"event":"start","url":"https://…"}
{"event":"info","title":"…","site":"YouTube","quality":"1080p","ext":"mp4","path":"/Users/…/Title.mp4"}
{"event":"progress","fraction":0.42,"downloaded":44040192,"total":104857600,"speed":6291456,"eta":9}
{"event":"process","stage":"Merging"}
{"event":"done","path":"/Users/…/Title.mp4","size":104857600,"seconds":17.2}
```

Others: `playlist` (title, items, count), `error` (url, error), `stopped` (url; path for
a saved live recording). A skipped file's `done` has `"skipped": true`. `--quiet`
prints only file paths.

Exit codes: `0` done, `1` a download failed, `2` bad usage, `130` stopped with Ctrl-C
(run it again to resume).

### Live streams

A live HLS stream records until Ctrl-C, which saves the file; a second Ctrl-C
discards it.

### Subscriptions

```sh
downit subs add https://www.youtube.com/@channel   # what's there now counts as seen (--all: download it all)
downit subs                                        # numbered list
downit subs check                                  # download what's new
downit subs remove 2
0 * * * * downit subs check --quiet                # cron: every hour
```

### AI agents

```json
{"mcpServers": {"downit": {"command": "downit", "args": ["mcp"]}}}
```

Tools: `get_media_info`, `download`, `get_subtitles`, `list_downloads`,
`list_subscriptions`, `subscribe`, `unsubscribe`. Files always go to the settings
folder; links to this computer or its network are refused; live streams don't
record; a download call takes up to 50 playlist items.

## FFmpeg

**FFmpeg** joins separate video and sound, converts (`--to`), cuts (`--section`),
  removes sponsors and writes metadata. `downit ffmpeg install` fetches a build
  into Downit's folder, or it uses one on your `PATH`. Without it, Downit saves
  what sites send (e.g. `.ts` for HLS) and picks formats that need no joining.

## Settings and files

`downit settings` lists everything: folder, file-name template, site/playlist
folders, media-server layout, skip existing, video/audio, quality, prefer H.264,
formats, metadata, thumbnails, file dates, sponsors, subtitles, downloads at once,
connections per download, speed limit, proxy, and a cookie file with your sign-ins.

Settings, the library, the app's unfinished downloads and subscriptions live in
`~/Library/Application Support/Downit` (macOS), `%AppData%\Downit` (Windows) or
`~/.config/Downit` (Linux). Set `DOWNIT_HOME` to use another folder.

## Desktop app

- **Downloads**: Paste links (or drop `.txt` files of links), inspect available formats/subtitles/playlist items (`Inspect` / `⌘I`), filter by status, view full error details, and manage live recordings. Paused and unfinished downloads stay in the list, paused, when you quit, and resume where they stopped. Playlists download top to bottom.
- **Browser**: Built-in WebKit browser (`⌘2`) that intercepts media streams (`.m3u8`, `.mpd`, `.mp4`, audio) as you play them and syncs sign-in cookies (`browser-cookies.txt`) with your downloads. `⌘L`, `⌘R`, `⌘[` and `⌘]` work as in other browsers.
- **Subscriptions & Settings**: Follow channels/playlists with hourly background checks, and share all settings (`browser-cookies`, `keep-awake`, FFmpeg, formats, proxy, templates) with the CLI.

## How it works

```
cmd/downit        entry point (opens window with no args, or runs CLI)
internal/app       MyGo native GUI: Downloads, Browser (WKWebView), Inspect, Subscriptions, Settings
internal/cli       commands, flag parsing, terminal output
internal/core      the get pipeline: pick formats → fetch → merge/cut/sponsors/convert/tag → file
internal/extract   site extractors (YouTube, Vimeo, X, TikTok, Twitch, …), direct links, HLS, any page
internal/download  multi-connection resumable HTTP, HLS (AES-128, fMP4, live)
internal/hls       playlist parser
internal/ff        FFmpeg operations and installer
internal/sponsor   SponsorBlock
internal/naming    file-name templates and media-server layout (.nfo, -thumb.jpg)
internal/mcp       MCP server
internal/store     library and subscriptions
internal/config    settings
```

Downloads split files into ranges fetched over several connections and record
finished chunks in `<file>.part.json`, so an interrupted download picks up where
it stopped. DRM-protected media can't be downloaded.

## Releasing

1. Set the version in `mygo.json`, `Makefile` and `internal/cli/cli.go`, and add its section
   to `CHANGELOG.md`, which becomes the release notes.
2. Commit and push, then run `make release`. It builds, signs and notarizes the app, and
   uploads it with its signed update to a draft GitHub release.
3. Publish the draft: `gh release edit v<version> --draft=false`. Installed apps offer the
   update at their next check.

It needs a Developer ID certificate in the keychain, the notary credentials saved as
`downit-notary` (`xcrun notarytool store-credentials downit-notary`), and the update key
(`UPDATE_KEY` in the `Makefile`). Installed apps only accept updates signed with that key, so
keep a backup of it.
