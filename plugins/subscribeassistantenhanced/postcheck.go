package main

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"
)

// ==================== 1. Completion Observation Timeout Manager (postcheck/timeout.py) ====================

func observationKindFromSignal(sig *CompletionSignal) string {
	if sig == nil {
		return ObsNone
	}
	if sig.Confidence == ConfidenceLow && equalStringSlice(sig.Signals, []string{"L:target_satisfied"}) {
		return ObsLowL
	}
	if sig.Confidence == ConfidenceLow && (equalStringSlice(sig.Signals, []string{"I:all_aired"}) || equalStringSlice(sig.Signals, []string{"I:cooldown"})) {
		return ObsLowI
	}
	if sig.Confidence == ConfidenceMedium && containsStrFold(sig.Signals, "L:target_satisfied") {
		return ObsMediumTargetComplete
	}
	if sig.Confidence == ConfidenceMedium {
		return ObsIMedium
	}
	if sig.Confidence == ConfidenceHigh {
		return ObsHighCompletion
	}
	if containsStrFold(sig.Signals, "M:mid_season") || (containsStrFold(sig.Signals, "F:unstable") && sig.VolatilityDirection == "down") {
		return ObsHardVeto
	}
	if containsStrFold(sig.Signals, "F:unstable") || !sig.Stable {
		return ObsUnstable
	}
	return ObsNone
}

func signalFromEvidence(ev CompletionEvidence) CompletionSignal {
	switch ev.ObservationKind {
	case ObsHardVeto:
		if ev.HardVeto != nil {
			return *ev.HardVeto
		}
	case ObsUnstable:
		if ev.UnstableSignal != nil {
			return *ev.UnstableSignal
		}
	case ObsMediumTargetComplete:
		if ev.TargetCompleteSignal != nil {
			return *ev.TargetCompleteSignal
		}
	case ObsHighCompletion:
		if ev.HighCompletion != nil {
			return *ev.HighCompletion
		}
	case ObsLowL:
		if ev.LocalSignal != nil {
			return *ev.LocalSignal
		}
	case ObsLowI:
		if ev.ILowSignal != nil {
			return *ev.ILowSignal
		}
	case ObsIMedium:
		if ev.ISignal != nil {
			return *ev.ISignal
		}
	}
	for _, s := range []*CompletionSignal{
		ev.HardVeto, ev.HighCompletion, ev.TargetCompleteSignal,
		ev.UnstableSignal, ev.LocalSignal, ev.ILowSignal, ev.ISignal,
	} {
		if s != nil {
			return *s
		}
	}
	return ev.PrimarySignal
}

func recordObservation(ctx context.Context, store *TaskStore, sub *SubscribeRecord, sig *CompletionSignal, totalEpisode int, now time.Time) {
	if store == nil || sub == nil || sub.ID <= 0 {
		return
	}
	sid := strconv.FormatInt(sub.ID, 10)
	ident := makeSubscribeIdentity(sub)
	nowSec := float64(now.Unix())
	_ = store.UpdateBlocks(ctx, func(m map[string]ObservationRecord) bool {
		if cur, exists := m[sid]; exists {
			if cur.Identity == nil || cur.Identity.Equals(ident) {
				return false // idempotent: never reset blocked_at on repeated vetoes
			}
		}
		rec := ObservationRecord{
			BlockedAt:       nowSec,
			ObservationKind: observationKindFromSignal(sig),
			TotalEpisode:    totalEpisode,
			Identity:        &ident,
			Reason:          "guard_veto",
		}
		if sig != nil {
			rec.Signals = append([]string(nil), sig.Signals...)
			rec.Confidence = sig.Confidence
			if sig.ScopeTotal > 0 {
				rec.TotalEpisode = sig.ScopeTotal
			}
			if sig.Reason != "" {
				rec.Reason = sig.Reason
			}
		}
		m[sid] = rec
		return true
	})
}

func clearObservation(ctx context.Context, store *TaskStore, subID int64) {
	if store == nil || subID <= 0 {
		return
	}
	sid := strconv.FormatInt(subID, 10)
	_ = store.UpdateBlocks(ctx, func(m map[string]ObservationRecord) bool {
		if _, ok := m[sid]; !ok {
			return false
		}
		delete(m, sid)
		return true
	})
}

func recordReleaseToken(ctx context.Context, store *TaskStore, sub *SubscribeRecord, sig CompletionSignal, totalEpisode int, now time.Time) {
	if store == nil || sub == nil || sub.ID <= 0 {
		return
	}
	sid := strconv.FormatInt(sub.ID, 10)
	ident := makeSubscribeIdentity(sub)
	total := sig.ScopeTotal
	if total <= 0 {
		total = totalEpisode
	}
	_ = store.UpdateReleases(ctx, func(m map[string]ReleaseTokenRecord) bool {
		m[sid] = ReleaseTokenRecord{
			Signals:      append([]string(nil), sig.Signals...),
			Confidence:   sig.Confidence,
			TotalEpisode: total,
			ReleasedAt:   float64(now.Unix()),
			Identity:     &ident,
		}
		return true
	})
}

func clearReleaseToken(ctx context.Context, store *TaskStore, subID int64) {
	if store == nil || subID <= 0 {
		return
	}
	sid := strconv.FormatInt(subID, 10)
	_ = store.UpdateReleases(ctx, func(m map[string]ReleaseTokenRecord) bool {
		if _, ok := m[sid]; !ok {
			return false
		}
		delete(m, sid)
		return true
	})
}

// consumeReleaseToken always consumes (deletes) any stored token; returns true iff identity & signal match.
func consumeReleaseToken(ctx context.Context, store *TaskStore, sub *SubscribeRecord, sig CompletionSignal, totalEpisode int) bool {
	if store == nil || sub == nil || sub.ID <= 0 {
		return false
	}
	sid := strconv.FormatInt(sub.ID, 10)
	ident := makeSubscribeIdentity(sub)
	total := sig.ScopeTotal
	if total <= 0 {
		total = totalEpisode
	}
	matched := false
	_ = store.UpdateReleases(ctx, func(m map[string]ReleaseTokenRecord) bool {
		tok, ok := m[sid]
		if !ok {
			return false
		}
		delete(m, sid)
		if tok.Identity != nil && !tok.Identity.Equals(ident) {
			return true
		}
		if tok.Confidence == sig.Confidence && equalStringSlice(tok.Signals, sig.Signals) &&
			(tok.TotalEpisode == 0 || tok.TotalEpisode == total) {
			matched = true
		}
		return true
	})
	return matched
}

func sameObservationFamily(a, b ObservationRecord) bool {
	return a.ObservationKind == b.ObservationKind &&
		equalStringSlice(a.Signals, b.Signals) &&
		(a.TotalEpisode == 0 || b.TotalEpisode == 0 || a.TotalEpisode == b.TotalEpisode)
}

// observationKindFromObservationRecord mirrors PendingTimeoutManager._observation_kind_from_observation_record:
// 从旧格式观察记录的 signals/confidence 恢复观察类别，避免旧记录被误判为无法解析而重置计时。
func observationKindFromObservationRecord(rec ObservationRecord) string {
	signals := rec.Signals
	conf := rec.Confidence
	if len(signals) == 0 && conf == "" && rec.TotalEpisode == 0 {
		return ""
	}
	if conf == ConfidenceLow && equalStringSlice(signals, []string{"L:target_satisfied"}) {
		return ObsLowL
	}
	if conf == ConfidenceLow && (equalStringSlice(signals, []string{"I:all_aired"}) || equalStringSlice(signals, []string{"I:cooldown"})) {
		return ObsLowI
	}
	if conf == ConfidenceMedium && containsStrFold(signals, "L:target_satisfied") {
		return ObsMediumTargetComplete
	}
	if conf == ConfidenceMedium {
		return ObsIMedium
	}
	if conf == ConfidenceHigh {
		return ObsHighCompletion
	}
	if containsStrFold(signals, "M:mid_season") {
		return ObsHardVeto
	}
	if containsStrFold(signals, "F:unstable") {
		return ObsUnstable
	}
	if equalStringSlice(signals, []string{"none"}) {
		return ObsNone
	}
	return ""
}

// sameLowIdentity mirrors PendingTimeoutManager._same_low_identity.
func sameLowIdentity(left, right ObservationRecord) bool {
	return left.ObservationKind == right.ObservationKind &&
		equalStringSlice(left.Signals, right.Signals) &&
		left.Confidence == right.Confidence &&
		(left.TotalEpisode == 0 || right.TotalEpisode == 0 || left.TotalEpisode == right.TotalEpisode)
}

// sameIFamily mirrors PendingTimeoutManager._same_i_family:
// I:all_aired 与 I:cooldown 属于同源 I 族，切换不重置计时。
func sameIFamily(left, right ObservationRecord) bool {
	isISignal := func(signals []string) bool {
		return equalStringSlice(signals, []string{"I:all_aired"}) || equalStringSlice(signals, []string{"I:cooldown"})
	}
	return left.ObservationKind == ObsLowI &&
		right.ObservationKind == ObsLowI &&
		isISignal(left.Signals) &&
		isISignal(right.Signals) &&
		(left.TotalEpisode == 0 || right.TotalEpisode == 0 || left.TotalEpisode == right.TotalEpisode)
}

func isAllowedCompletionInTimeout(ev CompletionEvidence, sig CompletionSignal, mode string) bool {
	if sig.Completed && sig.Confidence == ConfidenceHigh {
		return true
	}
	if !sig.Completed || sig.Confidence != ConfidenceMedium {
		return false
	}
	if ev.ObservationKind == ObsMediumTargetComplete || containsStrFold(sig.Signals, "L:target_satisfied") {
		return mode == "balanced" || mode == "loose"
	}
	return ev.ObservationKind == ObsIMedium || ev.ISignal != nil
}

func effectiveObservationTimeout(ev CompletionEvidence, sig CompletionSignal, cfg Config) float64 {
	base := float64(max(1, cfg.TimeoutReleaseDays)) * 86400
	if cfg.TimeoutCadenceAcceleration && (ev.CadenceExpired || sig.CadenceExpired) {
		return base / 2.0
	}
	return base
}

// checkObservation executes the complete upstream CompletionTimeoutManager.check_observation state machine.
func checkObservation(ctx context.Context, store *TaskStore, sub *SubscribeRecord, ev CompletionEvidence, cfg Config, now time.Time) CompletionObservationDecision {
	mode := cfg.CompletionGuardMode
	if sub == nil || sub.ID <= 0 {
		return CompletionObservationDecision{Action: "release_guard", Reason: "订阅无效", ExitPending: true}
	}
	if mode == "off" {
		clearObservation(ctx, store, sub.ID)
		clearReleaseToken(ctx, store, sub.ID)
		return CompletionObservationDecision{Action: "release_guard", Reason: "完成守卫已关闭", ExitPending: true}
	}
	sid := strconv.FormatInt(sub.ID, 10)
	ident := makeSubscribeIdentity(sub)
	nowSec := float64(now.Unix())

	allBlocks := store.ReadBlocks(ctx)
	rec, hasRec := allBlocks[sid]
	if hasRec && rec.Identity != nil && !rec.Identity.Equals(ident) {
		clearObservation(ctx, store, sub.ID)
		clearReleaseToken(ctx, store, sub.ID)
		hasRec = false
		rec = ObservationRecord{}
	}
	// 旧格式观察记录可能没有 observation_kind，仅保存 signals/confidence，需要按上游口径恢复观察类别后再参与状态机。
	if hasRec && strings.TrimSpace(rec.ObservationKind) == "" {
		rec.ObservationKind = observationKindFromObservationRecord(rec)
	}

	sig := signalFromEvidence(ev)
	// 上游 _snapshot_from_evidence 仅取 evidence.scope_total or signal.scope_total，
	// 不回退 sub.total_episode（避免 scope 为空时用订阅当前总集数误判“观察期间总集数增长”）。
	curTotal := ev.ScopeTotal
	if curTotal <= 0 {
		curTotal = sig.ScopeTotal
	}

	kind := ev.ObservationKind
	if kind == "" {
		kind = observationKindFromSignal(&sig)
	}
	snap := ObservationRecord{
		BlockedAt:       nowSec,
		ObservationKind: kind,
		Signals:         append([]string(nil), sig.Signals...),
		Confidence:      sig.Confidence,
		TotalEpisode:    curTotal,
		Reason:          nonEmptyOr(sig.Reason, "guard_veto"),
		Identity:        &ident,
	}
	if ev.HardVeto != nil {
		snap.ObservationKind = ObsHardVeto
		snap.Signals = append([]string(nil), ev.HardVeto.Signals...)
		snap.Confidence = ev.HardVeto.Confidence
		snap.Reason = nonEmptyOr(ev.HardVeto.Reason, "guard_veto")
	}

	writeObs := func(resetTimer bool) ObservationRecord {
		var saved ObservationRecord
		_ = store.UpdateBlocks(ctx, func(m map[string]ObservationRecord) bool {
			next := snap
			if !resetTimer {
				if cur, ok := m[sid]; ok && cur.BlockedAt > 0 {
					next.BlockedAt = cur.BlockedAt
				}
			}
			m[sid] = next
			saved = next
			return true
		})
		return saved
	}

	recParseable := hasRec && strings.TrimSpace(rec.ObservationKind) != ""

	// 1. Episode growth immediately releases guard observation
	if recParseable && rec.TotalEpisode > 0 && curTotal > 0 && curTotal > rec.TotalEpisode {
		clearObservation(ctx, store, sub.ID)
		clearReleaseToken(ctx, store, sub.ID)
		return CompletionObservationDecision{Action: "release_guard", Reason: "观察期间目标总集数增长", ExitPending: true}
	}

	// 2. Hard veto / Unstable: always hold
	if snap.ObservationKind == ObsHardVeto || snap.ObservationKind == ObsUnstable {
		reset := !recParseable || !sameObservationFamily(rec, snap)
		writeObs(reset)
		clearReleaseToken(ctx, store, sub.ID)
		return CompletionObservationDecision{Action: "hold", Reason: "继续观察", ExitPending: false}
	}

	// 3. Already allowed completion
	if isAllowedCompletionInTimeout(ev, sig, mode) {
		clearObservation(ctx, store, sub.ID)
		clearReleaseToken(ctx, store, sub.ID)
		return CompletionObservationDecision{Action: "allow_complete", Reason: "信号确认完结", ExitPending: true}
	}

	// 4. Medium target complete (only reaches here under strict mode)
	if snap.ObservationKind == ObsMediumTargetComplete {
		reset := !recParseable || !sameObservationFamily(rec, snap)
		saved := writeObs(reset)
		clearReleaseToken(ctx, store, sub.ID)
		effTimeout := effectiveObservationTimeout(ev, sig, cfg)
		if nowSec-saved.BlockedAt <= effTimeout {
			return CompletionObservationDecision{Action: "hold", Reason: "继续观察", ExitPending: false}
		}
		clearObservation(ctx, store, sub.ID)
		return CompletionObservationDecision{Action: "release_guard", Reason: "完成前观察到期", ExitPending: true}
	}

	// 5. Low-confidence observation (low_l or low_i)
	if (snap.ObservationKind == ObsLowL || snap.ObservationKind == ObsLowI) && sig.Completed && sig.Confidence == ConfidenceLow {
		reset := false
		if !hasRec || !recParseable {
			reset = true
		} else if sameLowIdentity(rec, snap) {
			reset = false
		} else if sameIFamily(rec, snap) {
			// I:all_aired / I:cooldown 同源切换沿用观察计时
			reset = false
		} else {
			reset = true
		}
		saved := writeObs(reset)
		clearReleaseToken(ctx, store, sub.ID)
		effTimeout := effectiveObservationTimeout(ev, sig, cfg)
		if nowSec-saved.BlockedAt <= effTimeout {
			return CompletionObservationDecision{Action: "hold", Reason: "继续观察", ExitPending: false}
		}
		recordReleaseToken(ctx, store, sub, sig, curTotal, now)
		clearObservation(ctx, store, sub.ID)
		return CompletionObservationDecision{Action: "release_with_token", Reason: "完成前观察到期", ExitPending: true, WriteReleaseToken: true}
	}

	// 6. No completion signal observation
	if !hasRec {
		clearReleaseToken(ctx, store, sub.ID)
		return CompletionObservationDecision{Action: "release_guard", Reason: "完成前观察记录缺失", ExitPending: true}
	}
	if !recParseable {
		writeObs(true)
		clearReleaseToken(ctx, store, sub.ID)
		return CompletionObservationDecision{Action: "hold", Reason: "继续观察", ExitPending: false}
	}
	clearReleaseToken(ctx, store, sub.ID)
	effTimeout := effectiveObservationTimeout(ev, sig, cfg)
	if nowSec-rec.BlockedAt <= effTimeout {
		return CompletionObservationDecision{Action: "hold", Reason: "继续观察", ExitPending: false}
	}
	clearObservation(ctx, store, sub.ID)
	return CompletionObservationDecision{Action: "release_guard", Reason: "完成前观察到期", ExitPending: true}
}

// ==================== 2. Completion Verifier & Rebuilder (postcheck/verifier.py & rebuilder.py) ====================

// parsePositiveIntValue 解析正整数；布尔值、非整数、零、负数和非法文本返回 false（对齐上游 _parse_positive_int）。
func parsePositiveIntValue(value any) (int, bool) {
	if value == nil {
		return 0, false
	}
	switch v := value.(type) {
	case bool:
		return 0, false
	case int:
		return v, v > 0
	case int32:
		return int(v), v > 0
	case int64:
		return int(v), v > 0
	case float64:
		if math.IsNaN(v) || math.IsInf(v, 0) || v <= 0 || v != math.Trunc(v) || v > math.MaxInt32 {
			return 0, false
		}
		return int(v), true
	case json.Number:
		n, err := v.Int64()
		if err != nil || n <= 0 {
			return 0, false
		}
		return int(n), true
	case string:
		t := strings.TrimSpace(v)
		if t == "" {
			return 0, false
		}
		n, err := strconv.Atoi(t)
		if err != nil || n <= 0 {
			return 0, false
		}
		return n, true
	}
	return 0, false
}

func anyToString(value any) string {
	if value == nil {
		return ""
	}
	if s, ok := value.(string); ok {
		return strings.TrimSpace(s)
	}
	return strings.TrimSpace(fmt.Sprint(value))
}

// snapshotIdentity 读取完成快照规范媒体身份；缺失时仅接受有效正整数 tmdbid 回退为 themoviedb。
func snapshotIdentity(snap CompletionSnapshot) (string, string) {
	src := strings.TrimSpace(snap.MediaSource)
	id := strings.TrimSpace(snap.MediaID)
	if src != "" && id != "" {
		return src, id
	}
	if tid, ok := parsePositiveIntValue(snap.LegacyTMDBID); ok {
		return "themoviedb", strconv.Itoa(tid)
	}
	return "", ""
}

// snapshotTMDBID 仅从 TMDB 身份解析正整数 TMDB ID，非 TMDB 或非法身份返回 false。
func snapshotTMDBID(snap CompletionSnapshot) (int, bool) {
	src, id := snapshotIdentity(snap)
	if src != "themoviedb" || id == "" {
		return 0, false
	}
	n, err := strconv.Atoi(id)
	if err != nil || n <= 0 {
		return 0, false
	}
	return n, true
}

func mappingNeedsIdentityMigration(mapping map[string]any) bool {
	if mapping == nil {
		return false
	}
	hasIdentity := anyToString(mapping["media_source"]) != "" && anyToString(mapping["media_id"]) != ""
	if hasIdentity {
		return false
	}
	_, ok := parsePositiveIntValue(mapping["tmdbid"])
	return ok
}

func snapshotNeedsMigration(snap CompletionSnapshot) bool {
	if strings.TrimSpace(snap.MediaSource) == "" || strings.TrimSpace(snap.MediaID) == "" {
		if _, ok := parsePositiveIntValue(snap.LegacyTMDBID); ok {
			return true
		}
	}
	return mappingNeedsIdentityMigration(snap.SubscribeConfig)
}

// migrateSnapshotRecord 迁移单条完成快照的外层及嵌套 subscribe_config 身份字段，返回 (记录, 是否变更)。
func migrateSnapshotRecord(snap CompletionSnapshot) (CompletionSnapshot, bool) {
	changed := false
	out := snap
	if strings.TrimSpace(out.MediaSource) == "" || strings.TrimSpace(out.MediaID) == "" {
		if tid, ok := parsePositiveIntValue(out.LegacyTMDBID); ok {
			out.MediaSource = "themoviedb"
			out.MediaID = strconv.Itoa(tid)
			out.LegacyTMDBID = nil
			changed = true
		}
	}
	if mappingNeedsIdentityMigration(out.SubscribeConfig) {
		tid, _ := parsePositiveIntValue(out.SubscribeConfig["tmdbid"])
		cfg := make(map[string]any, len(out.SubscribeConfig))
		for k, v := range out.SubscribeConfig {
			cfg[k] = v
		}
		cfg["media_source"] = "themoviedb"
		cfg["media_id"] = strconv.Itoa(tid)
		delete(cfg, "tmdbid")
		out.SubscribeConfig = cfg
		changed = true
	}
	return out, changed
}

// snapshotKey 生成完成快照身份键；旧格式回退 tmdbid，损坏快照按内容指纹区分避免误删。
func snapshotKey(snap CompletionSnapshot) string {
	season := ""
	if snap.Season != nil {
		season = strconv.Itoa(*snap.Season)
	}
	src, id := snapshotIdentity(snap)
	if src != "" && id != "" {
		return strings.Join([]string{src, id, season, snap.EpisodeGroupID}, "|")
	}
	fingerprint := ""
	if raw, err := json.Marshal(snap); err == nil {
		fingerprint = string(raw)
	} else {
		fingerprint = fmt.Sprintf("%#v", snap)
	}
	return strings.Join([]string{"__corrupted__", fingerprint, season, snap.EpisodeGroupID}, "|")
}

// migrateSnapshotIdentitiesInStore 将旧格式完成快照迁移为 V3 规范媒体身份，返回迁移记录数。
// 仅在存在待迁移记录时原子写盘；迁移后同键重复条目保留 completed_at 较新的一条。
func migrateSnapshotIdentitiesInStore(ctx context.Context, store *TaskStore) int {
	if store == nil {
		return 0
	}
	list := store.ReadSnapshots(ctx)
	need := false
	for _, snap := range list {
		if snapshotNeedsMigration(snap) {
			need = true
			break
		}
	}
	if !need {
		return 0
	}
	migrated := 0
	_ = store.UpdateSnapshots(ctx, func(items []CompletionSnapshot) ([]CompletionSnapshot, bool) {
		migrated = 0
		deduped := make([]CompletionSnapshot, 0, len(items))
		keyIndex := map[string]int{}
		for _, snap := range items {
			converted, changed := migrateSnapshotRecord(snap)
			if changed {
				migrated++
			}
			key := snapshotKey(converted)
			if idx, exists := keyIndex[key]; exists {
				if converted.CompletedAt >= deduped[idx].CompletedAt {
					deduped[idx] = converted
				}
				continue
			}
			keyIndex[key] = len(deduped)
			deduped = append(deduped, converted)
		}
		return deduped, true
	})
	return migrated
}

func formatSnapshotLabel(snap CompletionSnapshot) string {
	seasonSuffix := ""
	if snap.Season != nil {
		seasonSuffix = fmt.Sprintf(" S%d", *snap.Season)
	}
	name := ""
	if snap.SubscribeConfig != nil {
		if n, ok := snap.SubscribeConfig["name"].(string); ok {
			name = strings.TrimSpace(n)
		}
	}
	if name != "" {
		probe := &SubscribeRecord{Name: name, Type: MediaTypeTV, Season: snap.Season}
		return formatSubscribe(probe)
	}
	src := strings.TrimSpace(snap.MediaSource)
	id := strings.TrimSpace(snap.MediaID)
	if src != "" && id != "" {
		return fmt.Sprintf("%s:%s%s", src, id, seasonSuffix)
	}
	if tid, ok := parsePositiveIntValue(snap.LegacyTMDBID); ok {
		return fmt.Sprintf("TMDB %d%s", tid, seasonSuffix)
	}
	return "未知媒体" + seasonSuffix
}

func extractSubscribeConfigForSnapshot(sub *SubscribeRecord) map[string]any {
	if sub == nil {
		return map[string]any{}
	}
	src, id := subscribeMediaIdentity(sub)
	m := map[string]any{
		"name":              sub.Name,
		"year":              sub.Year,
		"media_source":      src,
		"media_id":          id,
		"tmdbid":            sub.TMDBID,
		"type":              resolveSubscribeMediaType(sub),
		"best_version":      sub.BestVersion,
		"best_version_full": sub.BestVersionFull,
	}
	if sub.Season != nil {
		m["season"] = *sub.Season
	}
	if eg := subscribeEpisodeGroup(sub); eg != "" {
		m["episode_group"] = eg
	}
	if sub.Keyword != "" {
		m["keyword"] = sub.Keyword
	}
	if sub.SavePath != "" {
		m["save_path"] = sub.SavePath
	}
	if len(sub.Sites) > 0 {
		m["sites"] = sub.Sites
	}
	if sub.Downloader != "" {
		m["downloader"] = sub.Downloader
	}
	if u := strings.TrimSpace(sub.Username); u != "" {
		m["username"] = u
	}
	if strings.TrimSpace(sub.TargetStorage) != "" {
		m["target_storage"] = sub.TargetStorage
	}
	if strings.TrimSpace(sub.ReleaseGroup) != "" {
		m["release_group"] = sub.ReleaseGroup
	}
	if strings.TrimSpace(sub.EpisodeOffset) != "" {
		m["episode_offset"] = sub.EpisodeOffset
	}
	if sub.UpgradeMinDelta > 0 {
		m["upgrade_min_delta"] = sub.UpgradeMinDelta
	}
	if sub.SkipLibraryCheck {
		m["skip_library_check"] = true
	}
	if sub.IncludeVariants {
		m["include_variants"] = true
	}
	if len(sub.IncludeVariantTypes) > 0 {
		m["include_variant_types"] = append([]string(nil), sub.IncludeVariantTypes...)
	}
	if vm := strings.TrimSpace(sub.VersionMode); vm != "" {
		m["version_mode"] = vm
	}
	if sub.Filter != "" {
		m["filter"] = sub.Filter
	}
	if len(sub.FilterGroups) > 0 {
		m["filter_groups"] = sub.FilterGroups
	}
	if sub.Include != "" {
		m["include"] = sub.Include
	}
	if sub.Exclude != "" {
		m["exclude"] = sub.Exclude
	}
	if sub.Quality != "" {
		m["quality"] = sub.Quality
	}
	if sub.Resolution != "" {
		m["resolution"] = sub.Resolution
	}
	if sub.Effect != "" {
		m["effect"] = sub.Effect
	}
	if sub.SearchIMDBID {
		m["search_imdbid"] = true
	}
	if sub.CustomWords != "" {
		m["custom_words"] = sub.CustomWords
	}
	if sub.MediaCategory != "" {
		m["media_category"] = sub.MediaCategory
	}
	return m
}

func saveCompletionSnapshot(ctx context.Context, store *TaskStore, sub *SubscribeRecord, mi *MediaInfo, scopeSource string, now time.Time) error {
	if store == nil || sub == nil || !isTVSub(sub) {
		return nil
	}
	tmdbID := subscribeTMDBID(sub)
	if tmdbID <= 0 {
		return nil
	}
	src, id := subscribeMediaIdentity(sub)
	if scopeSource == "" {
		scopeSource = "main_season"
		if subscribeEpisodeGroup(sub) != "" {
			scopeSource = "episode_group"
		}
	}
	snap := CompletionSnapshot{
		MediaSource:       src,
		MediaID:           id,
		Season:            subscribeSeason(sub),
		EpisodeGroupID:    subscribeEpisodeGroup(sub),
		ScopeSource:       scopeSource,
		TotalAtCompletion: sub.TotalEpisode,
		CompletedAt:       float64(now.Unix()),
		SubscribeImage:    getSubscribeImage(sub, mi),
		SubscribeConfig:   extractSubscribeConfigForSnapshot(sub),
	}
	key := snapshotKey(snap)
	return store.UpdateSnapshots(ctx, func(list []CompletionSnapshot) ([]CompletionSnapshot, bool) {
		kept := make([]CompletionSnapshot, 0, len(list)+1)
		for _, item := range list {
			if snapshotKey(item) != key {
				kept = append(kept, item)
			}
		}
		kept = append(kept, snap)
		return kept, true
	})
}

func cleanupExpiredSnapshots(ctx context.Context, store *TaskStore, retentionDays int, now time.Time) int {
	if store == nil {
		return 0
	}
	// 先迁移旧格式完成快照，避免缺少规范媒体身份的快照被误判或误删。
	migrateSnapshotIdentitiesInStore(ctx, store)
	retentionSec := float64(max(1, retentionDays)) * 86400
	nowSec := float64(now.Unix())
	removed := 0
	_ = store.UpdateSnapshots(ctx, func(list []CompletionSnapshot) ([]CompletionSnapshot, bool) {
		kept := make([]CompletionSnapshot, 0, len(list))
		for _, item := range list {
			if item.CompletedAt > 0 && nowSec-item.CompletedAt > retentionSec {
				removed++
				continue
			}
			kept = append(kept, item)
		}
		return kept, removed > 0
	})
	return removed
}

func resolveRebuildMode(ctx context.Context, api HostAPI, snap CompletionSnapshot) (bestVersion bool, bestVersionFull bool) {
	defBV, defBVF := false, false
	if api != nil {
		defBV, defBVF = api.GetDefaultTVSubscribeMode(ctx)
	}
	return resolveRebuildModeWithDefault(snap, defBV, defBVF)
}

func resolveRebuildModeWithDefault(snap CompletionSnapshot, defBV, defBVF bool) (bestVersion bool, bestVersionFull bool) {
	if !defBVF {
		return defBV, false
	}
	snapBV := parseFlexBool(snap.SubscribeConfig, "best_version", false)
	snapBVF := parseFlexBool(snap.SubscribeConfig, "best_version_full", false)
	if snapBV && !snapBVF {
		return true, false
	}
	return false, false
}

func isValidRebuiltSubscribe(sub *SubscribeRecord, snap CompletionSnapshot, reqStart, reqTotal int, wantBV bool) bool {
	if sub == nil {
		return false
	}
	src, id := subscribeMediaIdentity(sub)
	snapSrc, snapID := snapshotIdentity(snap)
	if snapSrc == "" || snapID == "" || src != snapSrc || id != snapID {
		return false
	}
	if subscribeEpisodeGroup(sub) != snap.EpisodeGroupID {
		return false
	}
	if snap.Season != nil && (sub.Season == nil || *sub.Season != *snap.Season) {
		return false
	}
	if sub.BestVersion != wantBV || sub.BestVersionFull {
		return false
	}
	actualStart := sub.StartEpisode
	if actualStart <= 0 {
		actualStart = 1
	}
	return actualStart <= reqStart && sub.TotalEpisode >= reqTotal
}

// runCompletionVerifyAll mirrors CompletionVerifier.verify_all().
func (p *Plugin) runCompletionVerifyAll(ctx context.Context, cfg Config) (checked int, rebuilt int) {
	now := p.now()
	cleanupExpiredSnapshots(ctx, p.store, cfg.VerifyRetentionDays, now)
	snaps := p.store.ReadSnapshots(ctx)
	if len(snaps) == 0 {
		return 0, 0
	}
	existingSubs, listErr := p.api.ListAllSubscribes(ctx)
	if listErr != nil {
		// 无法确认存量订阅时必须中止本轮，否则会把已有订阅误判为不存在而重复重建。
		p.recordAudit(ctx, "自动纠错", "完成快照校验", "读取订阅列表失败，跳过本轮重建", listErr.Error())
		return 0, 0
	}
	removeKeys := map[string]bool{}
	defBVLoaded := false
	defBV, defBVF := false, false

	for _, snap := range snaps {
		// 先迁移旧快照身份，确保匹配既有订阅、生成重建 payload 与移除键都使用同一规范媒体身份。
		normalizedSnap, _ := migrateSnapshotRecord(snap)
		tmdbID, ok := snapshotTMDBID(normalizedSnap)
		if !ok {
			p.recordAudit(ctx, "自动纠错", formatSnapshotLabel(snap), "缺少有效 TMDB 媒体身份，已跳过本轮校验", "")
			continue
		}
		if normalizedSnap.Season == nil {
			continue
		}
		checked++
		eps, err := p.api.FetchTMDBEpisodes(ctx, tmdbID, *normalizedSnap.Season, normalizedSnap.EpisodeGroupID)
		if err != nil || len(eps) == 0 {
			continue
		}
		curTotal := len(eps)
		if curTotal <= normalizedSnap.TotalAtCompletion {
			continue
		}
		// Match existing subscriptions for same (source, id, season, episode_group)
		snapSrc, snapID := snapshotIdentity(normalizedSnap)
		var matched []*SubscribeRecord
		for _, s := range existingSubs {
			src, id := subscribeMediaIdentity(s)
			if src == snapSrc && id == snapID &&
				subscribeEpisodeGroup(s) == normalizedSnap.EpisodeGroupID &&
				((s.Season == nil && normalizedSnap.Season == nil) || (s.Season != nil && normalizedSnap.Season != nil && *s.Season == *normalizedSnap.Season)) {
				matched = append(matched, s)
			}
		}

		removedFullBV := false
		var fullBV []*SubscribeRecord
		for _, s := range matched {
			if isFullBestVersionSub(s) {
				fullBV = append(fullBV, s)
			}
		}
		if !defBVLoaded {
			defBV, defBVF = p.api.GetDefaultTVSubscribeMode(ctx)
			defBVLoaded = true
		}
		wantBV, _ := resolveRebuildModeWithDefault(normalizedSnap, defBV, defBVF)
		reqStart := normalizedSnap.TotalAtCompletion + 1
		if len(fullBV) > 0 {
			deleteFailed := false
			for _, s := range fullBV {
				if derr := p.api.DeleteSubscribe(ctx, s.ID); derr != nil {
					// 旧洗版订阅删除失败时不能继续重建，否则会留下重复订阅；保留快照下一轮再试。
					deleteFailed = true
					p.recordAudit(ctx, "自动纠错", formatSnapshotLabel(normalizedSnap), "移除旧洗版订阅失败",
						fmt.Sprintf("订阅 #%d：%v", s.ID, derr))
					continue
				}
				removedFullBV = true
			}
			if deleteFailed {
				continue
			}
		} else {
			alreadyCovered := false
			for _, s := range matched {
				if s.TotalEpisode >= curTotal && isValidRebuiltSubscribe(s, normalizedSnap, reqStart, curTotal, wantBV) {
					alreadyCovered = true
					break
				}
			}
			if alreadyCovered {
				removeKeys[snapshotKey(snap)] = true
				removeKeys[snapshotKey(normalizedSnap)] = true
				continue
			}
			if len(matched) > 0 {
				// Normal or episode best-version already exists but hasn't reached curTotal; keep snapshot.
				continue
			}
		}

		// Rebuild subscription for added episodes
		if src, id := snapshotIdentity(normalizedSnap); src == "" || id == "" {
			p.recordAudit(ctx, "自动纠错", formatSnapshotLabel(normalizedSnap), "重建失败", "完成快照缺少有效媒体身份")
			continue
		}
		payload := map[string]any{}
		for k, v := range normalizedSnap.SubscribeConfig {
			switch k {
			case "id", "type", "media_source", "media_id", "season", "episode_group", "best_version", "best_version_full", "tmdbid":
				continue
			default:
				payload[k] = v
			}
		}
		if rawName, ok := payload["name"]; !ok || strings.TrimSpace(anyToString(rawName)) == "" {
			payload["name"] = fmt.Sprintf("TMDB %d", tmdbID)
		}
		payload["type"] = MediaTypeTV
		payload["tmdbid"] = tmdbID
		payload["season"] = *normalizedSnap.Season
		if normalizedSnap.EpisodeGroupID != "" {
			payload["episode_group"] = normalizedSnap.EpisodeGroupID
		}
		payload["best_version"] = wantBV
		payload["best_version_full"] = false
		payload["manual_total_episode"] = false
		payload["start_episode"] = reqStart
		payload["total_episode"] = curTotal
		payload["lack_episode"] = curTotal - normalizedSnap.TotalAtCompletion
		payload["state"] = "N"
		// 保留快照记录的原订阅归属；旧快照无 username 时留空由宿主按当前管理员归属，绝不改为插件名。

		newID, cerr := p.api.CreateSubscribe(ctx, payload)
		if cerr != nil || newID <= 0 {
			reason := "宿主未返回新订阅 ID"
			if cerr != nil {
				reason = cerr.Error()
			}
			p.recordAudit(ctx, "自动纠错", formatSnapshotLabel(normalizedSnap), "重建失败", reason)
			continue
		}
		created, gerr := p.api.GetSubscribe(ctx, newID)
		if gerr != nil {
			// 回读失败时保留快照等待下一轮复核，避免重复重建也避免误删刚创建的订阅。
			p.recordAudit(ctx, "自动纠错", formatSnapshotLabel(normalizedSnap), "重建结果待复核", "读取新订阅失败："+gerr.Error())
			continue
		}
		if created == nil {
			p.recordAudit(ctx, "自动纠错", formatSnapshotLabel(normalizedSnap), "重建结果待复核", "未查询到新订阅，已保留快照等待重试")
			continue
		}
		if !isValidRebuiltSubscribe(created, normalizedSnap, reqStart, curTotal, wantBV) {
			// Never leave an invalid duplicate subscription behind for the next verify round.
			_ = p.api.DeleteSubscribe(ctx, newID)
			p.recordAudit(ctx, "自动纠错", formatSnapshotLabel(normalizedSnap), "重建校验失败已回滚", "新建订阅参数校验未通过")
			continue
		}
		rebuilt++
		removeKeys[snapshotKey(snap)] = true
		removeKeys[snapshotKey(normalizedSnap)] = true
		actionText := "已自动重建订阅"
		if removedFullBV {
			actionText = "已移除旧洗版订阅并重建订阅"
		}
		p.recordAudit(ctx, "自动纠错", formatSnapshotLabel(normalizedSnap), actionText,
			fmt.Sprintf("TMDB 增集 %d→%d（新订阅 #%d）", normalizedSnap.TotalAtCompletion, curTotal, newID))
		if cfg.Notify {
			p.notifyPostcheckRebuild(ctx, normalizedSnap, curTotal, removedFullBV)
		}
	}

	if len(removeKeys) > 0 {
		_ = p.store.UpdateSnapshots(ctx, func(list []CompletionSnapshot) ([]CompletionSnapshot, bool) {
			kept := make([]CompletionSnapshot, 0, len(list))
			for _, item := range list {
				if !removeKeys[snapshotKey(item)] {
					kept = append(kept, item)
				}
			}
			return kept, len(kept) != len(list)
		})
	}
	return checked, rebuilt
}
