package ff

import (
	"crypto/sha256"
	"encoding/hex"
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
