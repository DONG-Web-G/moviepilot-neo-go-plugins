package bencode

import (
	"crypto/sha1"
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"testing"
)

func TestExtractInfoHashesV1HybridAndPureV2(t *testing.T) {
	pieces := strings.Repeat("a", 20)
	fileTree := "d1:xd6:lengthi1e4:pathl1:xeee"
	v1Info := "d6:lengthi1e4:name1:x12:piece lengthi16384e6:pieces20:" + pieces + "e"
	hybridInfo := "d9:file tree" + fileTree + "12:meta versioni2e4:name1:x12:piece lengthi16384e6:pieces20:" + pieces + "e"
	pureV2Info := "d9:file tree" + fileTree + "12:meta versioni2e4:name1:xe"

	sha1Of := func(s string) string {
		sum := sha1.Sum([]byte(s))
		return hex.EncodeToString(sum[:])
	}
	sha256Of := func(s string) string {
		sum := sha256.Sum256([]byte(s))
		return hex.EncodeToString(sum[:])
	}

	cases := []struct {
		name    string
		info    string
		wantV1  string
		wantV2  string
		wantErr bool
	}{
		{name: "v1", info: v1Info, wantV1: sha1Of(v1Info)},
		{name: "hybrid", info: hybridInfo, wantV1: sha1Of(hybridInfo), wantV2: sha256Of(hybridInfo)},
		{name: "pure v2", info: pureV2Info, wantV2: sha256Of(pureV2Info)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			raw := "d4:info" + tc.info + "e"
			v1, v2, name, err := ExtractInfoHashes([]byte(raw))
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if v1 != tc.wantV1 || v2 != tc.wantV2 {
				t.Fatalf("v1=%q want %q, v2=%q want %q", v1, tc.wantV1, v2, tc.wantV2)
			}
			if name != "x" {
				t.Fatalf("name=%q", name)
			}
		})
	}
}

func TestExtractInfoHashesRejectsMalformedStructures(t *testing.T) {
	pieces := strings.Repeat("a", 20)
	v1Info := "d6:lengthi1e4:name1:x12:piece lengthi16384e6:pieces20:" + pieces + "e"
	dupInfoKey := "d6:lengthi1e4:name1:x4:name1:y12:piece lengthi16384e6:pieces20:" + pieces + "e"
	metaV2NoTree := "d12:meta versioni2e4:name1:x12:piece lengthi16384e6:pieces20:" + pieces + "e"

	cases := []struct {
		name string
		raw  string
	}{
		{name: "trailing data", raw: "d4:info" + v1Info + "ex"},
		{name: "duplicate info key", raw: "d4:info" + v1Info + "4:info" + v1Info + "e"},
		{name: "duplicate info dict key", raw: "d4:info" + dupInfoKey + "e"},
		{name: "meta version 2 without file tree", raw: "d4:info" + metaV2NoTree + "e"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, _, _, err := ExtractInfoHashes([]byte(tc.raw)); err == nil {
				t.Fatal("expected error for malformed torrent")
			}
		})
	}
}
