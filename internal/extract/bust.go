package extract

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"regexp"
	"strconv"
)

// bustHeaders adds a few made-up headers. Some CDNs block requests by their
// header fingerprint; a random one gets through.
func bustHeaders(base map[string]string) map[string]string {
	letters := func(lo, hi int) string {
		const consonants = "bcdfghjklmnpqrstvwxz" // can't spell a real header
		b := make([]byte, lo+rand.IntN(hi-lo+1))
		for i := range b {
			b[i] = consonants[rand.IntN(len(consonants))]
		}
		return string(b)
	}
	out := map[string]string{}
	for k, v := range base {
		out[k] = v
	}
	for i, n := 0, 2+rand.IntN(5); i < n; i++ {
		out["X-"+letters(8, 20)] = letters(16, 32)
	}
	return out
}

var (
	reWafCS   = regexp.MustCompile(`id="cs"\s+class="([^"]+)"`)
	reWafName = regexp.MustCompile(`id="wci"\s+class="([^"]+)"`)
	reWafRCI  = regexp.MustCompile(`id="rci"\s+class="([^"]*)"`)
	reWafRS   = regexp.MustCompile(`id="rs"\s+class="([^"]*)"`)
)

// solveWAF answers a "Please wait..." proof-of-work page (TikTok's web
// firewall): find n where sha256(a + n) equals c. It returns the cookies to set.
func solveWAF(page []byte) (map[string]string, error) {
	cs := reWafCS.FindSubmatch(page)
	name := reWafName.FindSubmatch(page)
	if cs == nil || name == nil {
		return nil, fmt.Errorf("no challenge on the page")
	}
	raw := string(cs[1])
	for len(raw)%4 != 0 {
		raw += "="
	}
	b, err := base64.StdEncoding.DecodeString(raw)
	if err != nil {
		return nil, err
	}
	var ch map[string]any
	if err := json.Unmarshal(b, &ch); err != nil {
		return nil, err
	}
	v, _ := ch["v"].(map[string]any)
	as, _ := v["a"].(string)
	cstr, _ := v["c"].(string)
	a, err1 := base64.StdEncoding.DecodeString(as)
	want, err2 := base64.StdEncoding.DecodeString(cstr)
	if err1 != nil || err2 != nil || len(want) != sha256.Size {
		return nil, fmt.Errorf("unreadable challenge")
	}
	found := -1
	for i := 0; i <= 1_000_000; i++ {
		h := sha256.New()
		h.Write(a)
		h.Write([]byte(strconv.Itoa(i)))
		if string(h.Sum(nil)) == string(want) {
			found = i
			break
		}
	}
	if found < 0 {
		return nil, fmt.Errorf("couldn't solve the challenge")
	}
	ch["d"] = base64.StdEncoding.EncodeToString([]byte(strconv.Itoa(found)))
	enc, _ := json.Marshal(ch)
	cookies := map[string]string{string(name[1]): base64.StdEncoding.EncodeToString(enc)}
	if rn, rv := reWafRCI.FindSubmatch(page), reWafRS.FindSubmatch(page); rn != nil && rv != nil && len(rn[1]) > 0 && len(rv[1]) > 0 {
		cookies[string(rn[1])] = string(rv[1])
	}
	return cookies, nil
}
