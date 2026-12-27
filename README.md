<div align="center">
  <img src="resources/icon.png" width="112" alt="Downit icon">
  <h1>Downit</h1>
  <p><b>Save video and audio from the web. Paste a link, get a file.</b></p>
  <p>A native desktop app, a command line, and a tool for AI agents, all in one small binary.</p>
</div>

![Downit downloading two videos, with finished downloads below](docs/images/downloads.png)

## Why Downit

- **It's self-contained.** Downit is one Go binary of about 16 MB with its own site
  extractors and download engine. There is no Python and no yt-dlp to keep working.
- **It catches what a pasted link can't.** Open the page in the built-in browser, sign in
  if you need to, press play, and Downit lists the media it finds.
- **Interrupted downloads aren't lost.** Pause, quit or lose your connection, then resume
  where the download stopped.
- **The app and the command line are the same program.** They share settings, sign-ins and
  history, so you can click today and script tomorrow.

## What it does

### Catches media as you browse

Play a video in the Browser tab and its streams show up beside the page, ready to download.
Your sign-ins there carry over to downloads.

![The built-in browser playing a video, with the detected streams listed beside it](docs/images/browser.png)

### Lets you choose exactly what to save

Inspect a link to pick the quality and format, keep only a section, choose subtitles, or
select items from a playlist.

![The Inspect dialog, with quality, format and trim choices for a video](docs/images/inspect.png)

### And also

- **Follows channels and playlists**, and downloads what's new.
- **Cuts sponsors** out of YouTube videos, using SponsorBlock.
- **Records live streams** until you stop them.
- **Extracts audio** as M4A, MP3, Opus, FLAC or WAV, with title and artwork.
- **Organizes files** for Plex, Jellyfin, Emby and Kodi.

## Supported sites

YouTube, Vimeo, X, TikTok, Threads, Reddit, Twitch, Kick, SoundCloud, Dailymotion,
Streamable, Odysee, Bandcamp, Bilibili, Internet Archive, Bluesky and PeerTube, plus direct
media links, HLS and DASH streams, and pages that show their video plainly.

**What to expect:**

- DRM-protected media (Netflix, Disney+, Spotify and the like) can't be downloaded.
- Some sites, including YouTube and Vimeo, may ask you to sign in, depending on the video and
  your network. Sign in from the Browser tab, or pass a cookie file.
- Instagram and Facebook have no extractor of their own, because they show nothing to
  signed-out visitors.

## Get started

Download the disk image from the [latest release](https://github.com/limboy/downit/releases/latest),
open it and drag Downit to Applications. It needs a Mac with Apple silicon, and updates itself
from then on.

To build it yourself, or to get the `downit` command, you need [Go](https://go.dev/dl/) 1.27.3
or newer:

```sh
git clone https://github.com/limboy/downit.git
cd downit
make app        # the macOS app, under build/
make install    # the downit command, in ~/.local/bin
```

[FFmpeg](https://ffmpeg.org) is optional but recommended. The best qualities often come as
separate video and sound, and FFmpeg joins them. It also converts, trims and tags files.
Downit uses the one on your `PATH` or from Homebrew or MacPorts, or installs its own with
`downit ffmpeg install`.

## From the command line

```sh
downit                                  # open the app
downit <url>                            # download a link
downit get -a <url>                     # audio only
downit get -q 720 -o ~/Movies <url>     # up to 720p, into a folder
downit get --section 1:00-2:30 <url>    # just this part
downit subs add <channel-url>           # follow a channel
```

Add `--json` for one event per line, made for scripts. The
[reference](docs/reference.md) covers the commands, flags and settings.

## For AI agents

Downit is also an [MCP](https://modelcontextprotocol.io) server. Add it to your agent's
configuration, and it can look up links, download media and read subtitles:

```json
{"mcpServers": {"downit": {"command": "downit", "args": ["mcp"]}}}
```

## Development

`make` builds `bin/downit`, and `make test` runs the checks. The
[reference](docs/reference.md#how-it-works) has a map of the code.

Downit is modeled on [Downbit](https://downbit.app), and its interface is built with
[MyGo](https://github.com/egoist/mygo).

---

Download only what you have the right to save. The screenshots show
[Blender Studio](https://studio.blender.org) open movies.

Downit is released under the [MIT License](LICENSE).
