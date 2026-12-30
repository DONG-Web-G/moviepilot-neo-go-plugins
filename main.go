package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

type Plugin struct {
	mu      sync.RWMutex
	host    *pluginsdk.HostClient
	cfg     map[string]any
	started time.Time
}

func (p *Plugin) Manifest() pluginsdk.Manifest {
	return pluginsdk.Manifest{APIVersion: 1, Runtime: "binary", ID: "MeowNotify", StorageNamespace: "MeowNotify", Name: "MeoW消息通知", Version: "1.0.0", Description: "将 Neo 事件推送到 MeoW", Binary: "meownotify", Events: []string{"transfer.complete", "subscribe.matched", "media.scraped", "download.added"}, Permissions: []string{"config:read", "config:write", "kv:read", "kv:write"}}
}
func (p *Plugin) Init(ctx context.Context, h *pluginsdk.HostClient, req pluginsdk.InitRequest) (*pluginsdk.InitResponse, error) {
	p.host = h
	p.started = time.Now()
	p.cfg = req.Config
	if p.cfg == nil {
		p.cfg = map[string]any{}
	}
	return &pluginsdk.InitResponse{OK: true, Enabled: enabled(p.cfg)}, nil
}
func (p *Plugin) Stop(context.Context) error { return nil }
func enabled(c map[string]any) bool          { v, _ := c["enabled"].(bool); return v }
func (p *Plugin) HandleAction(ctx context.Context, r *pluginsdk.ActionRequest) *pluginsdk.ActionResponse {
	switch r.Action {
	case "/test":
		return p.send(ctx, "Neo 测试通知", "MeoW 消息通知插件已连接")
	case "/config":
		if r.Method == "GET" {
			return pluginsdk.OK(p.cfg)
		}
		var c map[string]any
		if err := r.DecodeJSON(&c); err != nil {
			return pluginsdk.Fail("配置格式错误")
		}
		p.mu.Lock()
		p.cfg = c
		p.mu.Unlock()
		if err := p.host.ConfigSave(ctx, c); err != nil {
			return pluginsdk.Fail(err.Error())
		}
		return pluginsdk.OK(map[string]any{"enabled": enabled(c)})
	}
	return pluginsdk.Fail("未知操作")
}
func (p *Plugin) OnEvent(ctx context.Context, ev pluginsdk.PluginEvent) error {
	p.mu.RLock()
	c := p.cfg
	p.mu.RUnlock()
	if !enabled(c) {
		return nil
	}
	title := fmt.Sprintf("Neo %s", ev.Type)
	text := title
	if ev.Payload != nil {
		if v, ok := ev.Payload["title"].(string); ok && v != "" {
			text = v
		}
	}
	_, _ = p.send(ctx, title, text)
	return nil
}
func (p *Plugin) send(ctx context.Context, title, text string) *pluginsdk.ActionResponse {
	p.mu.RLock()
	c := p.cfg
	p.mu.RUnlock()
	server, _ := c["server"].(string)
	nick, _ := c["nickname"].(string)
	if server == "" {
		server = "https://api.chuckfang.com"
	}
	if nick == "" {
		return pluginsdk.Fail("请先配置 MeoW 昵称")
	}
	endpoint := strings.TrimRight(server, "/") + "/" + url.PathEscape(nick)
	body, _ := json.Marshal(map[string]any{"title": title, "text": text, "category": "Neo通知"})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return pluginsdk.Fail(err.Error())
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return pluginsdk.Fail(err.Error())
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		return pluginsdk.Fail(fmt.Sprintf("MeoW 返回 HTTP %d", resp.StatusCode))
	}
	return pluginsdk.OK(map[string]any{"sent": true})
}
func main() {
	if err := pluginsdk.Serve(&Plugin{}); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
