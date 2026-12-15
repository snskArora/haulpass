package hashes

import (
	"encoding/hex"
	"testing"
)

// The hashes of empty input, as the reference tools print them.
func TestKnownAnswers(t *testing.T) {
	for algo, want := range map[string]string{
		SHA256: "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855",
		XXH3:   "99aa06d3014798d86001c324468d497f",
		BLAKE3: "af1349b9f5f9a1a6a0404dea36dcc9499bcb25c9adc112b7cc9a93cae41f3262",
	} {
		h, err := New(algo)
		if err != nil {
			t.Fatal(err)
		}
		if got := hex.EncodeToString(h.Sum(nil)); got != want {
			t.Errorf("%s of nothing = %s, want %s", algo, got, want)
		}
	}
	if _, err := New("md5"); err == nil {
		t.Error("md5 accepted")
	}
}
