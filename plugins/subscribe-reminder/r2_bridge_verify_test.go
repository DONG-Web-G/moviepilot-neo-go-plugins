package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

var r2SockSeq int32

func newR2HostClient(t *testing.T, handler http.Handler) *pluginsdk.HostClient {
	t.Helper()
	var ln net.Listener
	var err error
	var sockPath string
	for attempt := 0; attempt < 10; attempt++ {
		sockPath = filepath.Join(os.TempDir(), fmt.Sprintf("sr_r2_%d_%d_%d.sock", os.Getpid(), atomic.AddInt32(&r2SockSeq, 1), attempt))
		_ = os.Remove(sockPath)
		ln, err = net.Listen("unix", sockPath)
		if err == nil {
			break
		}
	}
	if ln == nil {
		t.Skipf("当前环境不支持 Unix domain socket: %v", err)
	}
	srv := &http.Server{Handler: handler}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() {
		_ = srv.Close()
		_ = ln.Close()
		_ = os.Remove(sockPath)
	})
	return pluginsdk.NewHostClient(ln.Addr().String(), "test-token")
}

func writeR2JSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

// 最新宿主策略：ListAllSubscribes 返回 501 时不回退 ListSubscribes，直接报错且只发 1 次请求。
func TestListAllSubscribes501DoesNotFallbackRealBridge(t *testing.T) {
	var plainCalls atomic.Int32
	var allCalls atomic.Int32
	client := newR2HostClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/host/v1/subscribes" {
			writeR2JSON(w, http.StatusNotFound, pluginsdk.APIResponse{Success: false, Message: "not found"})
			return
		}
		if r.URL.Query().Get("include_inactive") == "true" {
			allCalls.Add(1)
			writeR2JSON(w, http.StatusNotImplemented, pluginsdk.APIResponse{Success: false, Message: "当前宿主订阅网关不支持查询非活跃订阅"})
			return
		}
		plainCalls.Add(1)
		writeR2JSON(w, http.StatusOK, map[string]any{
			"items": []pluginsdk.SubscribeItem{{ID: 1, Name: "活跃剧", Type: mediaTypeTV, State: "N"}},
		})
	}))

	p := NewPlugin()
	p.host = client
	p.cfg = DefaultConfig()
	err := p.sendReminder(context.Background())
	if err == nil || !strings.Contains(err.Error(), "获取订阅列表失败") {
		t.Fatalf("501 应直接作为获取订阅列表错误返回，不回退: %v", err)
	}
	if allCalls.Load() != 1 || plainCalls.Load() != 0 {
		t.Fatalf("只应调用 1 次 include_inactive=true、0 次普通 ListSubscribes: all=%d plain=%d", allCalls.Load(), plainCalls.Load())
	}
}

// 最新宿主 ListAllSubscribes 正常返回 items（含 S/P）时完整读取。
func TestListAllSubscribesItemsKeyRealBridge(t *testing.T) {
	client := newR2HostClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("include_inactive") != "true" {
			t.Errorf("ListAllSubscribes 必须携带 include_inactive=true: %s", r.URL.RawQuery)
		}
		s0 := 0
		writeR2JSON(w, http.StatusOK, map[string]any{
			"items": []pluginsdk.SubscribeItem{
				{ID: 4, Name: "暂停剧", Type: mediaTypeTV, State: "S", Season: &s0},
				{ID: 5, Name: "待定剧", Type: mediaTypeTV, State: "P"},
			},
		})
	}))
	subs, err := client.ListAllSubscribes(context.Background(), "")
	if err != nil || len(subs) != 2 || subs[0].State != "S" || subs[1].State != "P" {
		t.Fatalf("全量订阅读取异常: subs=%+v err=%v", subs, err)
	}
}

func TestTVReminderEpisodeGroupNoRetryOnAnyBridgeError(t *testing.T) {
	cases := []struct {
		name string
		err  error
	}{
		{"能力不支持ErrUnsupportedCapability", pluginsdk.ErrUnsupportedCapability},
		{"内部错误500", &httpTestError{msg: "宿主 GET /host/v1/metadata/tmdb/tv/42/episodes 失败: HTTP status 500"}},
		{"503元数据不可用", &httpTestError{msg: "HTTP status 503"}},
		{"403权限不足", &httpTestError{msg: "HTTP status 403"}},
		{"请求超时", context.DeadlineExceeded},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			f := newFakeHost()
			f.episodesFn = func(int, pluginsdk.TMDBTVEpisodesOptions) (*pluginsdk.TMDBTVEpisodesResponse, error) {
				calls++
				return nil, tc.err
			}
			p := newTestPlugin(f, testNow())
			sub := &pluginsdk.SubscribeItem{
				Name: "剧集组不重试", Type: mediaTypeTV, MediaSource: "themoviedb", MediaID: "42",
				Season: intPtr(1), EpisodeGroup: "0123456789abcdef01234567",
			}
			if _, err := p.tvReminder(context.Background(), f, sub, testDate); err == nil {
				t.Fatalf("%s 应作为单订阅错误返回，绝不重试", tc.name)
			}
			if calls != 1 {
				t.Fatalf("%s 不得去分组重试（应仅 1 次请求，实际 %d 次）", tc.name, calls)
			}
			got := f.episodeRequests()
			if len(got) != 1 || got[0].EpisodeGroup != "0123456789abcdef01234567" {
				t.Fatalf("首次请求必须原样携带 episode_group: %#v", got)
			}
		})
	}
}

type httpTestError struct{ msg string }

func (e *httpTestError) Error() string { return e.msg }
