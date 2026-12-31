package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

// 第三轮：配置保存只面向最新宿主 ConfigGetWithRevision + ConfigSaveIfMatch（If-Match CAS），
// 在宿主最新配置之上叠加已知键（保留未知键/并发写入），绝不回退无条件 ConfigSave 整表盲写。

func TestSaveConfigUsesCASPreservesUnknownKeysAndRetriesConflict(t *testing.T) {
	f := newFakeHost()
	f.hostCfg = map[string]any{"custom_host_key": "keep-me", "enabled": false}
	f.conflictOnce = true
	p := newTestPlugin(f, testNow())
	if _, err := p.initWithHost(context.Background(), f, pluginsdk.InitRequest{Config: map[string]any{}}); err != nil {
		t.Fatalf("Init 返回错误: %v", err)
	}
	if err := p.saveConfig(context.Background(), map[string]any{"enabled": true, "time": 8}); err != nil {
		t.Fatalf("saveConfig 返回错误: %v", err)
	}
	// 1 次 412 冲突 + 1 次成功 = 2 次尝试，只记录 1 次成功写入。
	if f.saveAttemptCount() != 2 || len(f.savedConfigs()) != 1 {
		t.Fatalf("CAS 冲突应自动重试一次并成功写入: attempts=%d saved=%d", f.saveAttemptCount(), len(f.savedConfigs()))
	}
	saved := f.savedConfigs()[0]
	if saved["custom_host_key"] != "keep-me" || saved["concurrent_admin_key"] != "kept" {
		t.Fatalf("未知键与并发写入键必须保留: %#v", saved)
	}
	if saved["enabled"] != true || saved["time"] != 8 || saved[msgTypeMigratedKey] != true {
		t.Fatalf("本次保存的已知键未生效: %#v", saved)
	}
}

func TestInitOnlyOnceResetUsesCASPreservesUnknownKeys(t *testing.T) {
	f := newFakeHost()
	f.hostCfg = map[string]any{"custom_host_key": "keep-me", "onlyonce": true}
	p := newTestPlugin(f, testNow())
	if _, err := p.initWithHost(context.Background(), f, pluginsdk.InitRequest{Config: map[string]any{
		"enabled": false, "onlyonce": true, "time": 9, "subtype": []string{"movie"},
	}}); err != nil {
		t.Fatalf("Init 返回错误: %v", err)
	}
	saved := f.savedConfigs()
	if len(saved) != 1 {
		t.Fatalf("Init 复位 onlyonce 应写入 1 次，实际 %d 次", len(saved))
	}
	if saved[0]["onlyonce"] != false || saved[0]["custom_host_key"] != "keep-me" {
		t.Fatalf("onlyonce 复位未通过 CAS 保留未知键: %#v", saved[0])
	}
}

// caslessHost 只暴露 hostAPI 子集，不实现 configCASHost（模拟缺少乐观锁能力的宿主桥）。
type caslessHost struct{ hostAPI }

func TestConfigCASFailureModesNeverBlindWrite(t *testing.T) {
	cases := []struct {
		name         string
		build        func() (hostAPI, *fakeHost)
		wantAttempts int
	}{
		{"read_error", func() (hostAPI, *fakeHost) {
			f := newFakeHost()
			f.readErr = errors.New("宿主 500 读取失败")
			return f, f
		}, 0},
		{"save_error", func() (hostAPI, *fakeHost) {
			f := newFakeHost()
			f.saveErr = errors.New("宿主 500 写入失败")
			return f, f
		}, 1},
		{"cas_unsupported", func() (hostAPI, *fakeHost) {
			f := newFakeHost()
			f.hostCfg = map[string]any{"custom_host_key": "keep-me"}
			return &caslessHost{hostAPI: f}, f
		}, 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h, f := tc.build()
			p := newTestPlugin(f, testNow())
			if _, err := p.initWithHost(context.Background(), h, pluginsdk.InitRequest{Config: map[string]any{}}); err != nil {
				t.Fatalf("Init 返回错误: %v", err)
			}
			if err := p.saveConfig(context.Background(), map[string]any{"enabled": true, "onlyonce": true, "time": 8}); err == nil {
				t.Fatal("CAS 读取/写入失败时必须返回错误，绝不回退整表盲写")
			}
			if len(f.savedConfigs()) != 0 {
				t.Fatalf("失败路径不得记录成功写入: %#v", f.savedConfigs())
			}
			if got := p.currentConfig(); got.Enabled || got.Time != defaultHour {
				t.Fatalf("保存失败不应修改内存配置: %#v", got)
			}
			if f.saveAttemptCount() != tc.wantAttempts {
				t.Fatalf("失败路径只允许带 If-Match 的 CAS 写入尝试（期望 %d 次），不得无条件写入: attempts=%d", tc.wantAttempts, f.saveAttemptCount())
			}
		})
	}
}

// TestSaveConfigCASRealBridgeIfMatchAnd412Retry 通过真实 SDK HostClient（Unix Socket）验证
// 线协议：GET 取 ETag/X-Config-Revision → PUT 带 If-Match；收到 412 后重新读取并重试成功，
// 全程不存在不带 If-Match 的无条件 PUT。
func TestSaveConfigCASRealBridgeIfMatchAnd412Retry(t *testing.T) {
	var mu sync.Mutex
	rev := 1
	hostCfg := map[string]any{"custom_host_key": "keep-me", "enabled": false}
	puts := 0
	unconditional := 0
	var ifMatches []string

	client := newR2HostClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/host/v1/config" {
			writeR2JSON(w, http.StatusNotFound, pluginsdk.APIResponse{Success: false, Message: "not found"})
			return
		}
		mu.Lock()
		defer mu.Unlock()
		switch r.Method {
		case http.MethodGet:
			w.Header().Set("ETag", `"cfg-rev-`+strconv.Itoa(rev)+`"`)
			w.Header().Set("X-Config-Revision", strconv.Itoa(rev))
			writeR2JSON(w, http.StatusOK, hostCfg)
		case http.MethodPut:
			puts++
			ifMatch := strings.TrimSpace(r.Header.Get("If-Match"))
			ifMatches = append(ifMatches, ifMatch)
			if ifMatch == "" {
				unconditional++
				// 模拟宿主：无条件写入直接覆盖整表（插件绝不应走到这里）。
				var cfg map[string]any
				_ = json.NewDecoder(r.Body).Decode(&cfg)
				hostCfg = cfg
				rev++
				writeR2JSON(w, http.StatusOK, pluginsdk.APIResponse{Success: true})
				return
			}
			if puts == 1 {
				// 首次 PUT：模拟管理员并发修改配置推进到 rev=2，旧 If-Match 必须收到 412。
				hostCfg["concurrent_admin_key"] = "kept"
				rev = 2
				w.Header().Set("ETag", `"cfg-rev-2"`)
				w.Header().Set("X-Config-Revision", "2")
				writeR2JSON(w, http.StatusPreconditionFailed, map[string]any{
					"success": false, "message": "配置已被修改", "current_revision": "2", "etag": `"cfg-rev-2"`,
				})
				return
			}
			if strings.Trim(ifMatch, `"`) != "cfg-rev-"+strconv.Itoa(rev) && strings.Trim(ifMatch, `"`) != strconv.Itoa(rev) {
				writeR2JSON(w, http.StatusPreconditionFailed, map[string]any{"success": false, "message": "revision mismatch"})
				return
			}
			var cfg map[string]any
			_ = json.NewDecoder(r.Body).Decode(&cfg)
			hostCfg = cfg
			rev++
			w.Header().Set("ETag", `"cfg-rev-`+strconv.Itoa(rev)+`"`)
			w.Header().Set("X-Config-Revision", strconv.Itoa(rev))
			writeR2JSON(w, http.StatusOK, pluginsdk.APIResponse{Success: true})
		default:
			writeR2JSON(w, http.StatusMethodNotAllowed, pluginsdk.APIResponse{Success: false, Message: "method not allowed"})
		}
	}))

	p := NewPlugin()
	p.host = client
	p.cfg = DefaultConfig()
	if err := p.saveConfig(context.Background(), map[string]any{"enabled": true, "time": 8}); err != nil {
		t.Fatalf("真实桥 CAS 保存失败: %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if puts != 2 || unconditional != 0 {
		t.Fatalf("应 1 次 412 后重试成功且无无条件 PUT: puts=%d unconditional=%d ifMatches=%v", puts, unconditional, ifMatches)
	}
	for _, v := range ifMatches {
		if strings.TrimSpace(v) == "" {
			t.Fatalf("所有 PUT 必须携带 If-Match: %v", ifMatches)
		}
	}
	if hostCfg["custom_host_key"] != "keep-me" || hostCfg["concurrent_admin_key"] != "kept" {
		t.Fatalf("CAS 保存丢失未知键或并发写入键: %#v", hostCfg)
	}
	if hostCfg["enabled"] != true || hostCfg[msgTypeMigratedKey] != true {
		t.Fatalf("已知键未写入: %#v", hostCfg)
	}
	if got := p.currentConfig(); !got.Enabled || got.Time != 8 {
		t.Fatalf("保存后内存配置未更新: %#v", got)
	}
}
