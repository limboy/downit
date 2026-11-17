package mcp

import "testing"

func TestSubtitleText(t *testing.T) {
	in := "WEBVTT\nKind: captions\nLanguage: en\n\n00:00:00.000 --> 00:00:01.000\nHello <c>there</c>\n\n00:00:01.000 --> 00:00:02.000\nHello there\nfriend &amp; more\n"
	if got, want := SubtitleText(in), "Hello there\nfriend & more"; got != want {
		t.Errorf("got %q want %q", got, want)
	}
}
