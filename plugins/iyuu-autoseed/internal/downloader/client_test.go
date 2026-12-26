package downloader

import "testing"

func TestNormalizeType(t *testing.T) {
	cases := map[string]string{
		"qb":           "qbittorrent",
		"qBittorrent":  "qbittorrent",
		" qbittorrent": "qbittorrent",
		"tr":           "transmission",
		"Transmission": "transmission",
		"":             "",
		"deluge":       "",
	}
	for in, want := range cases {
		if got := NormalizeType(in); got != want {
			t.Errorf("NormalizeType(%q)=%q want %q", in, got, want)
		}
	}
	if !IsQBit("QB") || IsQBit("transmission") {
		t.Error("IsQBit mismatch")
	}
}
