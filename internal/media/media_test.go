package media

import "testing"

var yt = &Media{Formats: []Format{
	{ID: "18", Height: 360, VCodec: "avc1", ACodec: "mp4a", TBR: 500},
	{ID: "137", Height: 1080, VCodec: "avc1", ACodec: "none", TBR: 4000},
	{ID: "248", Height: 1080, VCodec: "vp9", ACodec: "none", TBR: 3000},
	{ID: "136", Height: 720, VCodec: "avc1", ACodec: "none", TBR: 2000},
	{ID: "140", Ext: "m4a", VCodec: "none", ACodec: "mp4a", ABR: 128},
	{ID: "140-drc", Ext: "m4a", VCodec: "none", ACodec: "mp4a", ABR: 128, Note: "DRC"},
	{ID: "251", Ext: "webm", VCodec: "none", ACodec: "opus", ABR: 160},
}}

func ids(s Selection) string {
	out := ""
	for i, f := range s.Formats {
		if i > 0 {
			out += "+"
		}
		out += f.ID
	}
	return out
}

func TestSelect(t *testing.T) {
	cases := []struct {
		o    SelectOptions
		want string
	}{
		{SelectOptions{CanMerge: true}, "137+251"},
		{SelectOptions{CanMerge: true, PreferH264: true}, "137+140"},
		{SelectOptions{CanMerge: true, MaxHeight: 720}, "136+251"},
		{SelectOptions{CanMerge: false}, "18"},
		{SelectOptions{Audio: true}, "140"},
		{SelectOptions{IDs: "248+251", CanMerge: true}, "248+251"},
	}
	for _, c := range cases {
		s, err := Select(yt, c.o)
		if err != nil || ids(s) != c.want {
			t.Errorf("%+v: got %s (%v), want %s", c.o, ids(s), err, c.want)
		}
	}
	if _, err := Select(yt, SelectOptions{IDs: "999"}); err == nil {
		t.Error("unknown id should fail")
	}
}
