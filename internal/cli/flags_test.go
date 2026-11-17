package cli

import "testing"

func TestFlagsInterleaved(t *testing.T) {
	f := newFlags()
	a := f.boolean("a", "audio", "")
	q := f.str("q", "quality", "Q", "")
	s := f.str("", "subs,sub-langs", "L", "")
	if err := f.parse([]string{"https://x/1", "-aq", "720", "--sub-langs=en,de", "https://x/2", "--", "-weird"}); err != nil {
		t.Fatal(err)
	}
	if !*a || *q != "720" || *s != "en,de" || len(f.args) != 3 || f.args[2] != "-weird" {
		t.Errorf("a=%v q=%q s=%q args=%v", *a, *q, *s, f.args)
	}
	if err := newFlags().parse([]string{"--nope"}); err == nil {
		t.Error("unknown flag should fail")
	}
}
