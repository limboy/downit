package app

import (
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"unicode"
	"unicode/utf8"
)

// The engine's messages speak to someone at a terminal; these are the
// window's words for the same advice.
var cliAdvice = []struct {
	re   *regexp.Regexp
	with string
}{
	{regexp.MustCompile("run `downit ffmpeg install`"), "install it in Settings"},
	{regexp.MustCompile("open it with `downit browse`"), "open it in the Browser tab, play the video, and download from Media"},
	{regexp.MustCompile(`sign in by exporting your \S+ cookies and passing --cookies FILE.*$`), signInAdvice},
	{regexp.MustCompile(`pass --cookies with .*$`), signInAdvice},
	{regexp.MustCompile(`^--to needs`), "Converting needs"},
	{regexp.MustCompile(`^--section needs`), "Trimming needs"},
	{regexp.MustCompile(`^settings cookies:`), "The cookie file in Settings can't be read:"},
}

const signInAdvice = "sign in with the Browser tab, then try again"

// friendlyError rewords an engine message for the window.
func friendlyError(msg string) string {
	for _, a := range cliAdvice {
		msg = a.re.ReplaceAllLiteralString(msg, a.with)
	}
	// A sentence starts with a capital, but a link or a name in code doesn't.
	first, _, _ := strings.Cut(msg, " ")
	if r, n := utf8.DecodeRuneInString(msg); unicode.IsLower(r) && !strings.ContainsAny(first, "./:_-") {
		msg = string(unicode.ToUpper(r)) + msg[n:]
	}
	return msg
}

// tildePath shortens a path in the home folder.
func tildePath(p string) string {
	home, err := os.UserHomeDir()
	if err != nil || home == "" || runtime.GOOS == "windows" {
		return p
	}
	if p == home {
		return "~"
	}
	if rest, ok := strings.CutPrefix(p, home+string(filepath.Separator)); ok {
		return "~/" + rest
	}
	return p
}

// revealLabel names showing a file in the system's file manager.
func revealLabel() string {
	switch runtime.GOOS {
	case "darwin":
		return "Show in Finder"
	case "windows":
		return "Show in Explorer"
	}
	return "Show in Folder"
}

func trashName() string {
	if runtime.GOOS == "windows" {
		return "Recycle Bin"
	}
	return "Trash"
}
