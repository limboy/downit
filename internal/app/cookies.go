package app

import (
	"strings"

	"github.com/egoist/mygo"

	"downit/internal/config"
	"downit/internal/netx"
)

// syncBrowserCookies exports cookies from the built-in browser's session to
// browser-cookies.txt so the download engine (and CLI) can reuse sign-ins.
func syncBrowserCookies() (count int, domains int, err error) {
	if !mygo.App.IsReady() {
		return 0, 0, nil
	}
	list, err := mygo.DefaultSession().Cookies.List(mygo.CookieFilter{})
	if err != nil {
		return 0, 0, err
	}
	out := make([]netx.Cookie, 0, len(list))
	seenDom := map[string]bool{}
	for _, c := range list {
		out = append(out, netx.Cookie{
			Domain:   c.Domain,
			Path:     c.Path,
			Secure:   c.Secure,
			HTTPOnly: c.HTTPOnly,
			Expires:  c.Expires,
			Name:     c.Name,
			Value:    c.Value,
		})
		seenDom[strings.TrimPrefix(c.Domain, ".")] = true
	}
	if err := netx.SaveCookies(config.File("browser-cookies.txt"), out); err != nil {
		return 0, 0, err
	}
	return len(out), len(seenDom), nil
}
