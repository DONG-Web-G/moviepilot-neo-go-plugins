package downloader

import "testing"

func TestNormalizeType(t *testing.T) {
	cases := map[string]string{
		"qb":           "qbittorrent",
		"qBittorrent":  "qbittorrent",
		" qbittorrent": "qbittorrent",
		"tr":           "transmission",
		"Transmission": "transmission",
		"rt":           "rtorrent",
		"rTorrent":     "rtorrent",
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
	if !IsTransmission("TR") || IsTransmission("qbittorrent") {
		t.Error("IsTransmission mismatch")
	}
	if !IsRTorrent("RT") || IsRTorrent("transmission") {
		t.Error("IsRTorrent mismatch")
	}
}

func TestNewNormalizesHost(t *testing.T) {
	c, err := New(Config{Type: "qb", Host: "http://nas:8080/api/v2/"})
	if err != nil {
		t.Fatal(err)
	}
	if q, ok := c.(*QBClient); !ok || q.baseURL != "http://nas:8080" {
		t.Errorf("qb baseURL = %+v", c)
	}
	c2, err := New(Config{Type: "tr", Host: "http://nas:9091/transmission/web/"})
	if err != nil {
		t.Fatal(err)
	}
	if tr, ok := c2.(*TRClient); !ok || tr.rpcURL != "http://nas:9091/transmission/rpc" {
		t.Errorf("tr rpcURL = %+v", c2)
	}
}
