package main

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

func TestHostSnapshotProgressAndRawStateContract(t *testing.T) {
	snap := pluginsdk.DownloaderSnapshot{
		Name: "qb", Type: "qbittorrent",
		Torrents: []map[string]any{
			{"hash": "ABC", "name": "one", "progress": 1.0, "state": "seeding", "raw_state": "checkingUP", "save_path": "/downloads", "tags": []any{"a"}},
			{"hash": "def", "name": "two", "progress": 100.0, "state": "paused", "raw_state": "pausedUP", "completed": true},
			{"hash": "ghi", "name": "three", "progress": 100.0, "state": "seeding", "raw_state": "uploading", "completed": false},
		},
	}
	got := torrentsFromSnapshot(snap)
	if len(got) != 3 {
		t.Fatalf("expected 3 torrents, got %d", len(got))
	}
	if got[0].Hash != "abc" || got[0].State != "checkingUP" {
		t.Fatalf("raw_state/hash not normalized: %+v", got[0])
	}
	// progress=1 在宿主快照中表示 1%，不是 100%。
	if got[0].Progress != 0.01 {
		t.Fatalf("1%% progress got %v, want 0.01", got[0].Progress)
	}
	st0 := torrentState{progress: got[0].Progress, state: got[0].State}
	if st0.readyToSeed() {
		t.Fatal("checkingUP 1% torrent must not be ready to seed")
	}
	st1 := torrentState{progress: got[1].Progress, state: got[1].State, amountLeft: got[1].AmountLeft, errored: got[1].Errored}
	if !st1.readyToSeed() {
		t.Fatalf("completed pausedUP 100%% torrent should be ready: %+v", got[1])
	}
	st2 := torrentState{progress: got[2].Progress, state: got[2].State, amountLeft: got[2].AmountLeft, errored: got[2].Errored}
	if st2.readyToSeed() {
		t.Fatal("completed=false must block readyToSeed")
	}
}

func TestPercentAnyHostPercent(t *testing.T) {
	cases := []struct {
		in   any
		want float64
	}{
		{0.5, 0.005},
		{1.0, 0.01},
		{50.0, 0.5},
		{100.0, 1},
		{"12.5", 0.125},
		{nil, 0},
	}
	for _, c := range cases {
		if got := percentAny(c.in); got != c.want {
			t.Errorf("percentAny(%v)=%v, want %v", c.in, got, c.want)
		}
	}
}

func TestSameDownloaderChecksHostNames(t *testing.T) {
	if !sameDownloader(Config{FromDownloader: "QB", ToDownloader: "qb"}) {
		t.Fatal("same host downloader names must be rejected")
	}
	if sameDownloader(Config{FromDownloader: "qb", ToDownloader: "tr", FromHost: "http://x", ToHost: "http://x", FromType: "qb", ToType: "qb"}) {
		t.Fatal("different selected downloader names must be allowed even with legacy host fields")
	}
}

func TestPanelStateHidesLegacyPasswordsAndHasVersion(t *testing.T) {
	p := NewPlugin()
	p.cfg.FromPass = "secret1"
	p.cfg.ToPass = "secret2"
	st := p.buildPanelState(context.Background())
	if st.Version != pluginVersion {
		t.Fatalf("panel version %q != pluginVersion %q", st.Version, pluginVersion)
	}
	for _, k := range []string{"from_pass", "to_pass"} {
		if _, ok := st.Config[k]; ok {
			t.Errorf("panel config leaked %s", k)
		}
	}
	p.mu.RLock()
	full := p.configMapLocked()
	p.mu.RUnlock()
	if full["from_pass"] != "secret1" || full["to_pass"] != "secret2" {
		t.Fatalf("full config must retain legacy passwords: %#v", full)
	}
}

func TestPathMappingFieldsUseTextarea(t *testing.T) {
	p := NewPlugin()
	st := p.buildPanelState(context.Background())
	want := map[string]bool{"frompath": true, "topath": true, "nopaths": true}
	for _, f := range st.Fields {
		if want[f.Key] {
			if f.Type != "textarea" {
				t.Errorf("field %s type=%q, want textarea (multi-line mappings/nopaths)", f.Key, f.Type)
			}
			delete(want, f.Key)
		}
	}
	if len(want) != 0 {
		t.Fatalf("missing fields: %v", want)
	}
}

func TestCronCanBeExplicitlyCleared(t *testing.T) {
	p := NewPlugin()
	p.applyConfigMap(map[string]any{"enabled": true})
	if p.cfg.Cron == "" {
		t.Fatal("absent cron key must preserve existing value")
	}
	p.applyConfigMap(map[string]any{"cron": ""})
	if p.cfg.Cron != "" {
		t.Fatalf("explicit empty cron should disable schedule, got %q", p.cfg.Cron)
	}
	jobs := p.cronJobsLocked()
	if len(jobs) != 2 || jobs[0].ID != "TorrentTransferJob" || jobs[0].Expr != "" {
		t.Fatalf("empty cron should keep job list non-empty and pause run job via empty Expr, got %#v", jobs)
	}
	if jobs[1].ID != "TorrentTransferCheckJob" || jobs[1].Expr == "" {
		t.Fatalf("check job should stay scheduled while enabled, got %#v", jobs)
	}
	// 空切片会被 omitempty 省略导致宿主无法清空旧 cron；确认序列化后 cron_jobs 仍存在且非 nil。
	raw, err := json.Marshal(pluginsdk.InitResponse{OK: true, CronJobs: jobs})
	if err != nil {
		t.Fatalf("marshal init response: %v", err)
	}
	var round struct {
		CronJobs []pluginsdk.CronJobSpec `json:"cron_jobs"`
	}
	if err := json.Unmarshal(raw, &round); err != nil || round.CronJobs == nil {
		t.Fatalf("init response must keep non-nil cron_jobs, got %s (err=%v)", string(raw), err)
	}
}

func TestTorrentMissingMessageDetection(t *testing.T) {
	for _, msg := range []string{"下载任务不存在: abc", "torrent not found", "未找到种子", "No such torrent"} {
		if !isTorrentMissingMessage(msg) {
			t.Errorf("expected missing message: %q", msg)
		}
	}
	for _, msg := range []string{"权限不足", "宿主未删除种子", "connection reset"} {
		if isTorrentMissingMessage(msg) {
			t.Errorf("unexpected missing classification: %q", msg)
		}
	}
}

func TestUnknownActionReturnsFailure(t *testing.T) {
	p := NewPlugin()
	resp := p.HandleAction(context.Background(), &pluginsdk.ActionRequest{Action: "/does-not-exist", Method: http.MethodPost})
	if resp == nil {
		t.Fatal("nil response")
	}
	var env struct {
		Success bool   `json:"success"`
		Message string `json:"message"`
	}
	if err := json.Unmarshal(resp.Body, &env); err != nil {
		t.Fatalf("invalid response: %v", err)
	}
	if env.Success || env.Message == "" {
		t.Fatalf("unknown action must fail, got success=%v msg=%q", env.Success, env.Message)
	}
}
