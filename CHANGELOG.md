# Changelog

Each version's section is also its release notes, on GitHub and in the app's update window.

## 0.1.2

- **Higher Bilibili stream quality.** When Bilibili's standard endpoint caps unauthenticated playback at 480P even though higher tiers are available, Downit retries with `try_look=1` to unlock up to 1080P.
- **Fixes Bilibili cookie scoping.** Cookies copied to the Bilibili API client are now scoped to `.bilibili.com` so `api.bilibili.com` receives them instead of keeping them host-only on `www.bilibili.com`.

## 0.1.1

- **Finds the FFmpeg you already have.** The app said FFmpeg wasn't installed when it came from Homebrew or MacPorts, because apps opened from Finder or the Dock don't see your shell's `PATH`. Downit now looks in their folders too.

## 0.1.0

The first release of Downit: save video and audio from the web.

- **Paste a link, get a file.** Downit has its own extractors for YouTube, Vimeo, X, TikTok, Threads, Reddit, Twitch, Bilibili and more, and also takes direct media links, HLS and DASH streams.
- **Built-in browser.** Play a video and its streams show up beside the page, ready to download. Your sign-ins carry over to downloads.
- **Choose what to save.** Inspect a link to pick the quality and format, keep only a section, choose subtitles, or select items from a playlist.
- **Resumes where it stopped.** Paused and unfinished downloads are kept when you quit.
- **Subscriptions.** Follow channels and playlists, and new items download by themselves.
- **Command line and AI agents.** The same program works in the terminal and as an MCP server.
- **Automatic updates.** Downit checks for new versions once a day and shows what changed. Choose **Downit › Check for Updates…** to check sooner.

This release needs a Mac with Apple silicon. [FFmpeg](https://ffmpeg.org) is optional but recommended; Downit can install it from Settings.
