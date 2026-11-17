package core

import "testing"

func TestParseSection(t *testing.T) {
	for in, want := range map[string][2]float64{"1:00-2:30": {60, 150}, "1:00-": {60, -1}, "90-100.5": {90, 100.5}, "1:02:03-1:02:04": {3723, 3724}} {
		got, err := ParseSection(in)
		if err != nil || got != want {
			t.Errorf("%s: %v %v", in, got, err)
		}
	}
	for _, bad := range []string{"1:00", "2:00-1:00", "x-1"} {
		if _, err := ParseSection(bad); err == nil {
			t.Errorf("%s should fail", bad)
		}
	}
}

func TestParseItems(t *testing.T) {
	got, err := ParseItems("1,3,5-7")
	if err != nil || len(got) != 5 || !got[1] || !got[3] || !got[6] || got[2] {
		t.Fatalf("%v %v", got, err)
	}
	if _, err := ParseItems("3-1"); err == nil {
		t.Error("3-1 should fail")
	}
}
