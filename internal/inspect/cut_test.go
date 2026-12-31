package inspect

import (
	"testing"

	"anicli-tui/internal/transfer/mkvtest"
)

// A beginning that ends among the tracks says how much is missing, wherever it ends:
// the tracks after it would be left out without a word.
func TestHeaderThatIsCut(t *testing.T) {
	raw := mkvtest.Video(500, "jpn A_FLAC", "por A_AAC")
	all := 0
	for n := 600; n <= len(raw); n++ {
		info, err := ParseMKVHeader(raw[:n], int64(len(raw)))
		if err != nil || len(info.Video) == 0 {
			continue
		}
		if info.Missing != int64(len(raw)-n) {
			t.Fatalf("with %d of %d bytes: %d missing, %d audio track(s)", n, len(raw), info.Missing, len(info.Audio))
		}
		all = len(info.Audio)
	}
	if all != 2 {
		t.Errorf("the whole has %d audio track(s)", all)
	}
	// What comes after the tracks may be missing.
	if info, err := ParseMKVHeader(append(raw, 0x1F, 0x43, 0xB6), 1<<30); err != nil || info.Missing != 0 {
		t.Errorf("%d missing, %v", info.Missing, err)
	}
}
