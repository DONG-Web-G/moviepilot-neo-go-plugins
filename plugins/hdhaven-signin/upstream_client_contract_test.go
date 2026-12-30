package main

import (
	"context"
	"testing"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

func contractPlugin(fetch func(pluginsdk.NetFetchRequest) (*pluginsdk.NetFetchResponse, error)) (*Plugin, *fakeHost) {
	fh := newFakeHost()
	fh.fetchFn = fetch
	p := NewPlugin()
	p.host = fh
	p.cfg = defaultConfig()
	p.cfg.Cookie = "hdh_session=contract-test"
	return p, fh
}

func TestUpstreamClientContractCheckinNoBodyAndNoRedirectWhenSupported(t *testing.T) {
	p, fh := contractPlugin(func(req pluginsdk.NetFetchRequest) (*pluginsdk.NetFetchResponse, error) {
		return &pluginsdk.NetFetchResponse{StatusCode: 200, ContentType: "application/json", Body: `{"success":true,"data":{"earned":"6.9","points":"105.7","outcome":"暴击"}}`}, nil
	})
	p.features = map[string]bool{pluginsdk.HostFeatureNetFetchNoRedirect: true}
	res, aerr := p.checkin(context.Background(), p.cfg, "gambler")
	if aerr != nil || res.Reward != 6 || res.PointsAfter == nil || *res.PointsAfter != 105 {
		t.Fatalf("upstream safe_int_value / response parse mismatch: res=%+v err=%v", res, aerr)
	}
	if len(fh.fetches) != 1 {
		t.Fatalf("fetch count=%d", len(fh.fetches))
	}
	got := fh.fetches[0]
	if got.Method != "POST" || got.Body != "" || got.Headers["Content-Type"] != "" || got.URL != "https://hdhaven.com/api/account/checkin/gamble" {
		t.Fatalf("checkin wire contract mismatch: %+v", got)
	}
	if got.FollowRedirects == nil || *got.FollowRedirects {
		t.Fatalf("expected follow_redirects=false when host supports it: %+v", got.FollowRedirects)
	}
	if got.Headers["Cookie"] != p.cfg.Cookie || got.Headers["sec-fetch-site"] != "same-origin" || got.Headers["Origin"] != "https://hdhaven.com" {
		t.Fatalf("required browser/session headers missing: %+v", got.Headers)
	}
}

func TestUpstreamClientContractGainPriorityStopsAtInvalidEarned(t *testing.T) {
	p, _ := contractPlugin(func(pluginsdk.NetFetchRequest) (*pluginsdk.NetFetchResponse, error) {
		return &pluginsdk.NetFetchResponse{StatusCode: 200, ContentType: "application/json", Body: `{"success":true,"data":{"earned":"bad","reward":20,"points":50}}`}, nil
	})
	res, aerr := p.checkin(context.Background(), p.cfg, "normal")
	if aerr != nil || res.Reward != 0 {
		t.Fatalf("invalid earned must default 0 instead of falling back to reward: res=%+v err=%v", res, aerr)
	}
}

func TestUpstreamClientContractCloudflarePrecedesHTTPStatusAndIsRetryable(t *testing.T) {
	p, _ := contractPlugin(func(pluginsdk.NetFetchRequest) (*pluginsdk.NetFetchResponse, error) {
		return &pluginsdk.NetFetchResponse{StatusCode: 429, ContentType: "text/html", Body: `<html><title>Checking your browser</title></html>`}, nil
	})
	_, aerr := p.checkin(context.Background(), p.cfg, "normal")
	if aerr == nil || aerr.Kind != errKindCloudflare || !aerr.isRetryable() {
		t.Fatalf("Cloudflare HTML on 429 must precede rate limit and be retryable: %+v", aerr)
	}
	_, aerr = p.getAccount(context.Background(), p.cfg)
	if aerr == nil || aerr.Kind != errKindCloudflare {
		t.Fatalf("account refresh must also classify CF challenge first: %+v", aerr)
	}
}

func TestUpstreamClientContractNonCF403UsesBusinessFailureKind(t *testing.T) {
	p, _ := contractPlugin(func(pluginsdk.NetFetchRequest) (*pluginsdk.NetFetchResponse, error) {
		return &pluginsdk.NetFetchResponse{StatusCode: 403, ContentType: "application/json", Body: `{"success":false,"message":"签到权限不足 cloudflare 字样不应误判"}`}, nil
	})
	_, aerr := p.checkin(context.Background(), p.cfg, "normal")
	if aerr == nil || aerr.Kind != errKindCheckinFailed {
		t.Fatalf("business 403 should be checkin_failed, got %+v", aerr)
	}
	_, aerr = p.getAccount(context.Background(), p.cfg)
	if aerr == nil || aerr.Kind != errKindAccountFailed {
		t.Fatalf("business 403 on account should be account_failed, got %+v", aerr)
	}
}

func TestUpstreamClientContractAccountFieldPathsAndPlainSuccess(t *testing.T) {
	p, _ := contractPlugin(func(req pluginsdk.NetFetchRequest) (*pluginsdk.NetFetchResponse, error) {
		if req.Method == "GET" {
			return &pluginsdk.NetFetchResponse{StatusCode: 200, ContentType: "application/json", Body: `{"success":true,"data":{"username":"u1","nickname":"昵称","points":"77.8","is_member":false,"checkin_today":true,"last_checkin":"2026-12-30","user_number":42,"level":{"key":"lv3","name":"三级"},"retention":{"state":"active","deadline":"2027-01-30"}}}`}, nil
		}
		return &pluginsdk.NetFetchResponse{StatusCode: 201, ContentType: "text/plain", Body: "OK"}, nil
	})
	acc, aerr := p.getAccount(context.Background(), p.cfg)
	if aerr != nil || acc.Name != "昵称" || acc.Points != 77 || acc.Level != "三级" || acc.UserNumber != "42" || acc.RetentionState != "active" || acc.RetentionDeadline != "2027-01-30" || !acc.CheckinToday {
		t.Fatalf("account field mapping mismatch: acc=%+v err=%v", acc, aerr)
	}
	res, aerr := p.checkin(context.Background(), p.cfg, "normal")
	if aerr != nil || !res.Success || res.Already || res.Reward != 0 {
		t.Fatalf("non-CF non-JSON 201 should follow upstream success fallback: res=%+v err=%v", res, aerr)
	}
}
