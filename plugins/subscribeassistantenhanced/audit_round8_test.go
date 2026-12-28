package main

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
)

// versionedMockHostAPI 在基础 mock 之上实现带版本维度的宿主受控变更接口，
// 用于断言多版本订阅回滚时 version_id 是否被正确透传。
type versionedMockHostAPI struct {
	*mockHostAPI
	versionedMutateCalls   []string
	versionedBackfillCalls []string
}

func (v *versionedMockHostAPI) HostMutateBestVersionVersioned(_ context.Context, subID int64, action string, episodes []int, versionID string, archiveIfComplete bool) (bool, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.versionedMutateCalls = append(v.versionedMutateCalls, fmt.Sprintf("%d:%s:%s:%v", subID, action, versionID, episodes))
	return v.hostMutateOK, nil
}

func (v *versionedMockHostAPI) HostBackfillSubscribeEpisodesVersioned(_ context.Context, subID int64, episodes []int, versionID string, markBestSatisfied bool) (bool, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.versionedBackfillCalls = append(v.versionedBackfillCalls, fmt.Sprintf("%d:%s:%v", subID, versionID, episodes))
	return v.hostBackfillOK, nil
}

func auditHasActionReason(p *Plugin, ctx context.Context, action, reasonNeedle string) bool {
	for _, it := range p.store.ReadAuditHistory(ctx) {
		if it.Action == action && strings.Contains(it.Reason, reasonNeedle) {
			return true
		}
	}
	return false
}

func multiVersionTVSub(id int64) *SubscribeRecord {
	return &SubscribeRecord{
		ID: id, Name: "多版本剧", Type: MediaTypeTV, TMDBID: 11010, Season: intPtr(1),
		State: "R", BestVersion: true, CompletedEpisodes: []int{1, 2, 3},
		TotalEpisode: 12, StartEpisode: 1, VersionMode: "all",
	}
}

// v1.0.15 回退路径：HostRollbackSubscribeEpisodes 未提供时，completed_episodes 更新被 422 拒绝后
// 必须把下载历史中的 version_id 透传给受控洗版 rollback，避免空版本清空其它版本。
func TestAudit8LegacyFallbackRollbackPassesVersionID(t *testing.T) {
	now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	p, mock := newTestPlugin(now)
	wrapped := &versionedMockHostAPI{mockHostAPI: mock}
	p.api = wrapped
	ctx := context.Background()

	sub := multiVersionTVSub(1101)
	mock.subs[sub.ID] = sub
	mock.updateErr = errors.New("HTTP 422 rejected_fields=[completed_episodes]")
	mock.hostMutateOK = true

	if rolled := p.rollbackDeletedDownloadEpisodes(ctx, sub, []int{2, 3}, "v2"); !rolled {
		t.Fatal("versioned host rollback success must mark rolledBack=true")
	}
	if len(wrapped.versionedMutateCalls) != 1 || wrapped.versionedMutateCalls[0] != "1101:rollback:v2:[2 3]" {
		t.Fatalf("expected versioned rollback 1101:rollback:v2:[2 3], got %v", wrapped.versionedMutateCalls)
	}
	if len(mock.hostMutateCalls) != 0 {
		t.Fatalf("unversioned rollback must not be called when versioned bridge is available: %v", mock.hostMutateCalls)
	}
}

// 多版本订阅在 v1.0.15 回退路径缺少 version_id 时必须保守跳过，不能落入空版本 rollback。
func TestAudit8LegacyFallbackRollbackSkipsMultiVersionWithoutVersionID(t *testing.T) {
	now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	p, mock := newTestPlugin(now)
	wrapped := &versionedMockHostAPI{mockHostAPI: mock}
	p.api = wrapped
	ctx := context.Background()

	sub := multiVersionTVSub(1102)
	mock.subs[sub.ID] = sub
	mock.updateErr = errors.New("HTTP 422 rejected_fields=[completed_episodes]")
	mock.hostMutateOK = true

	if rolled := p.rollbackDeletedDownloadEpisodes(ctx, sub, []int{2, 3}); rolled {
		t.Fatal("multi-version rollback without version_id must be skipped, not reported as rolled back")
	}
	if len(wrapped.versionedMutateCalls) != 0 || len(mock.hostMutateCalls) != 0 {
		t.Fatalf("no host mutation may run for multi-version rollback without version_id: versioned=%v legacy=%v",
			wrapped.versionedMutateCalls, mock.hostMutateCalls)
	}
	if !auditHasActionReason(p, ctx, "回退已完成集数跳过", "version_id") {
		t.Fatalf("expected skip audit mentioning version_id, got %+v", p.store.ReadAuditHistory(ctx))
	}
}

// 无基线/基线更新失败时的洗版优先级回滚同样必须限定版本。
func TestAudit8BestVersionRollbackVersionSemantics(t *testing.T) {
	now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	ctx := context.Background()

	t.Run("multi-version passes version_id", func(t *testing.T) {
		p, mock := newTestPlugin(now)
		wrapped := &versionedMockHostAPI{mockHostAPI: mock}
		p.api = wrapped
		mock.hostMutateOK = true
		sub := multiVersionTVSub(1103)
		p.rollbackBestVersionPriorityWithEpisodes(ctx, sub, "", []int{2, 3}, "v3")
		if len(wrapped.versionedMutateCalls) != 1 || wrapped.versionedMutateCalls[0] != "1103:rollback:v3:[2 3]" {
			t.Fatalf("expected versioned rollback 1103:rollback:v3:[2 3], got %v", wrapped.versionedMutateCalls)
		}
		if len(mock.hostMutateCalls) != 0 {
			t.Fatalf("unversioned rollback must not be called: %v", mock.hostMutateCalls)
		}
	})

	t.Run("multi-version missing version_id skips", func(t *testing.T) {
		p, mock := newTestPlugin(now)
		wrapped := &versionedMockHostAPI{mockHostAPI: mock}
		p.api = wrapped
		mock.hostMutateOK = true
		sub := multiVersionTVSub(1104)
		p.rollbackBestVersionPriorityWithEpisodes(ctx, sub, "", []int{2, 3})
		if len(wrapped.versionedMutateCalls) != 0 || len(mock.hostMutateCalls) != 0 {
			t.Fatalf("multi-version rollback without version_id must skip host mutation: versioned=%v legacy=%v",
				wrapped.versionedMutateCalls, mock.hostMutateCalls)
		}
		if !auditHasActionReason(p, ctx, "洗版优先级回滚跳过", "version_id") {
			t.Fatalf("expected skip audit mentioning version_id, got %+v", p.store.ReadAuditHistory(ctx))
		}
	})

	t.Run("single-version does not pass historical version id", func(t *testing.T) {
		p, mock := newTestPlugin(now)
		wrapped := &versionedMockHostAPI{mockHostAPI: mock}
		p.api = wrapped
		mock.hostMutateOK = true
		sub := &SubscribeRecord{
			ID: 1105, Name: "单版本剧", Type: MediaTypeTV, TMDBID: 11050, Season: intPtr(1),
			State: "R", BestVersion: true, CompletedEpisodes: []int{1, 2, 3}, TotalEpisode: 12,
		}
		p.rollbackBestVersionPriorityWithEpisodes(ctx, sub, "", []int{2, 3}, "v-legacy")
		if len(wrapped.versionedMutateCalls) != 1 || wrapped.versionedMutateCalls[0] != "1105:rollback::[2 3]" {
			t.Fatalf("single-version rollback must not forward version_id, got %v", wrapped.versionedMutateCalls)
		}
	})
}

// handleTorrentDeleted 的二次洗版回滚路径（步骤 4）必须携带任务记录的 version_rule_id。
func TestAudit8HandleTorrentDeletedPassesTaskVersionID(t *testing.T) {
	now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	p, mock := newTestPlugin(now)
	wrapped := &versionedMockHostAPI{mockHostAPI: mock}
	p.api = wrapped
	ctx := context.Background()

	sub := multiVersionTVSub(1106)
	mock.subs[sub.ID] = sub
	mock.hostMutateOK = true
	if err := p.store.UpdateTorrents(ctx, func(m map[string]TorrentTask) bool {
		m["hash-1106"] = TorrentTask{
			Hash: "hash-1106", SubscribeID: sub.ID, Episodes: []int{2, 3},
			Enclosure: "https://example.invalid/1106.torrent", VersionRuleID: "v4",
		}
		return true
	}); err != nil {
		t.Fatal(err)
	}

	p.handleTorrentDeleted(ctx, p.currentConfig(), sub, "hash-1106", "manual", "手动删种", "qb", false, false)
	if len(wrapped.versionedMutateCalls) != 1 || wrapped.versionedMutateCalls[0] != "1106:rollback:v4:[2 3]" {
		t.Fatalf("handleTorrentDeleted must forward task version_rule_id to best-version rollback, got %v", wrapped.versionedMutateCalls)
	}
}

// 宿主按 job.ID 精确派发；未知/过期 jobID 不得触发全量巡检，已知任务仍正常执行。
func TestAudit8OnCronUnknownJobIDIgnored(t *testing.T) {
	now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	p, mock := newTestPlugin(now)
	ctx := context.Background()
	mock.listErr = errors.New("list must not be invoked by unknown job id")

	if err := p.OnCron(ctx, "SubscribeAssistantEnhanced_legacy_unknown"); err != nil {
		t.Fatalf("unknown job id must be ignored, got %v", err)
	}
	if len(p.store.ReadAuditHistory(ctx)) != 0 {
		t.Fatalf("unknown job id must not run any checks, audit=%+v", p.store.ReadAuditHistory(ctx))
	}
	// 已知 jobID 仍应派发到对应巡检（listErr 使元数据检查立刻返回错误以证明已执行）。
	if err := p.OnCron(ctx, "SubscribeAssistantEnhanced_meta_check"); err == nil {
		t.Fatal("known job id must still execute its check and surface list error")
	}
}
