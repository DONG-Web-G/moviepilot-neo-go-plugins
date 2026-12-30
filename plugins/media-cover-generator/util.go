package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"
)

const logTag = "[MediaCoverGenerator] "

func sha256Hex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// stableJSON 生成稳定顺序的 JSON（Go 对 map 键排序），用于事件去重与源签名。
func stableJSON(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		return fmt.Sprintf("%v", v)
	}
	return string(b)
}

func intValue(v any) (int, bool) {
	switch t := v.(type) {
	case int:
		return t, true
	case int64:
		return int(t), true
	case float64:
		return int(t), true
	case json.Number:
		n, err := t.Int64()
		return int(n), err == nil
	case string:
		n, err := strconv.Atoi(strings.TrimSpace(t))
		return n, err == nil
	default:
		return 0, false
	}
}

// stableHash 与上游 source signature 的稳定输入哈希配合使用。
func stableHash(parts ...any) string {
	return sha256Hex([]byte(stableJSON(parts)))
}

func parseDurationSeconds(v any) time.Duration {
	if n, ok := intValue(v); ok {
		return time.Duration(n) * time.Second
	}
	return 0
}

func roundToInt(v float64) int {
	return int(math.Round(v))
}

func parseBoolLoose(v any) (bool, bool) {
	switch t := v.(type) {
	case bool:
		return t, true
	case string:
		b, err := strconv.ParseBool(strings.TrimSpace(t))
		if err != nil {
			return false, false
		}
		return b, true
	case float64:
		return t != 0, true
	case int:
		return t != 0, true
	default:
		return false, false
	}
}
