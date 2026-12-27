package ff

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestCheckSHA256Text(t *testing.T) {
	sum := sha256.Sum256([]byte("ffmpeg-zip"))
	good := hex.EncodeToString(sum[:])

	if err := checkSHA256Text(good, good+"  ffmpeg.zip\n"); err != nil {
		t.Fatalf("matching sha256 rejected: %v", err)
	}
	bad := "0000000000000000000000000000000000000000000000000000000000000000"
	if err := checkSHA256Text(good, bad+"  ffmpeg.zip"); err == nil {
		t.Fatalf("mismatched sha256 should fail")
	}
	if err := checkSHA256Text(good, "<html>not a checksum</html>"); err != nil {
		t.Fatalf("non-sha256 content should be ignored, got %v", err)
	}
}

func TestPath(t *testing.T) {
	// Each case puts FFmpeg in some of these folders and names the one to use.
	const own, onPath, brew, ports = "own", "path", "brew", "ports"
	tests := []struct {
		name  string
		files map[string]os.FileMode
		want  string
	}{
		{"none", nil, ""},
		{"own copy first", map[string]os.FileMode{own: 0o755, onPath: 0o755, brew: 0o755}, own},
		{"PATH before install folders", map[string]os.FileMode{onPath: 0o755, brew: 0o755}, onPath},
		{"install folder when not on PATH", map[string]os.FileMode{brew: 0o755}, brew},
		{"install folders in order", map[string]os.FileMode{brew: 0o755, ports: 0o755}, brew},
		{"skips one that can't be run", map[string]os.FileMode{brew: 0o644, ports: 0o755}, ports},
		{"only one that can't be run", map[string]os.FileMode{brew: 0o644}, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if runtime.GOOS == "windows" && tt.files[brew] == 0o644 {
				t.Skip("Windows has no executable bit")
			}
			root := t.TempDir()
			t.Setenv("DOWNIT_HOME", filepath.Join(root, own))
			t.Setenv("PATH", filepath.Join(root, onPath))
			old := systemDirs
			systemDirs = []string{filepath.Join(root, brew), filepath.Join(root, ports)}
			t.Cleanup(func() { systemDirs = old })

			file := func(where string) string {
				if where == own {
					return Installed()
				}
				return filepath.Join(root, where, exe("ffmpeg"))
			}
			for where, mode := range tt.files {
				if err := os.MkdirAll(filepath.Dir(file(where)), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(file(where), nil, mode); err != nil {
					t.Fatal(err)
				}
			}

			want := ""
			if tt.want != "" {
				want = file(tt.want)
			}
			if got := Path(); got != want {
				t.Errorf("Path() = %q, want %q", got, want)
			}
		})
	}
}
