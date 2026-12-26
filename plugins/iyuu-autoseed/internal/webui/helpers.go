package webui

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"strconv"
	"strings"
)

// WriteJSON writes a standard JSON response on a plugin proxy ResponseWriter.
func WriteJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

// WriteOK writes {"success":true,"data":data,"message":msg}.
func WriteOK(w http.ResponseWriter, data any, msg string) {
	WriteJSON(w, http.StatusOK, map[string]any{
		"success": true,
		"message": msg,
		"data":    data,
	})
}

// WriteErr writes {"success":false,"message":msg}.
func WriteErr(w http.ResponseWriter, status int, msg string) {
	WriteJSON(w, status, map[string]any{
		"success": false,
		"message": msg,
	})
}

// DecodeBody decodes JSON body into dst. 空 body、JSON null 及尾部多余内容均视为错误。
func DecodeBody(r *http.Request, dst any) error {
	if r == nil || r.Body == nil {
		return errors.New("请求体为空")
	}
	defer r.Body.Close()
	dec := json.NewDecoder(r.Body)
	if err := dec.Decode(dst); err != nil {
		return err
	}
	if err := dec.Decode(&struct{}{}); err != io.EOF {
		return errors.New("请求体包含多余内容")
	}
	if m, ok := dst.(*map[string]any); ok && (m == nil || *m == nil) {
		return errors.New("请求体不能为空")
	}
	return nil
}

// AsString extracts string from arbitrary config map value.
// 数组按行拼接（同时兼容多行文本与逗号分隔的消费方）；数字采用精确格式，避免科学计数法。
func AsString(m map[string]any, key, def string) string {
	if m == nil {
		return def
	}
	v, ok := m[key]
	if !ok || v == nil {
		return def
	}
	switch s := v.(type) {
	case string:
		return s
	case []string:
		return strings.Join(s, "\n")
	case []any:
		parts := make([]string, 0, len(s))
		for _, item := range s {
			if item == nil {
				continue
			}
			parts = append(parts, scalarToString(item))
		}
		return strings.Join(parts, "\n")
	case json.Number:
		return s.String()
	case float64:
		return strconv.FormatFloat(s, 'f', -1, 64)
	case int:
		return strconv.Itoa(s)
	case int64:
		return strconv.FormatInt(s, 10)
	default:
		return fmt.Sprint(v)
	}
}

func scalarToString(v any) string {
	switch t := v.(type) {
	case string:
		return t
	case json.Number:
		return t.String()
	case float64:
		return strconv.FormatFloat(t, 'f', -1, 64)
	case bool:
		return strconv.FormatBool(t)
	default:
		return fmt.Sprint(v)
	}
}

// AsBool extracts bool from arbitrary config map value.
func AsBool(m map[string]any, key string, def bool) bool {
	if m == nil {
		return def
	}
	v, ok := m[key]
	if !ok || v == nil {
		return def
	}
	switch b := v.(type) {
	case bool:
		return b
	case string:
		l := strings.ToLower(strings.TrimSpace(b))
		if l == "true" || l == "1" || l == "yes" || l == "on" {
			return true
		}
		if l == "false" || l == "0" || l == "no" || l == "off" {
			return false
		}
	case float64:
		return b != 0
	case int:
		return b != 0
	case json.Number:
		if n, err := b.Float64(); err == nil {
			return n != 0
		}
	}
	return def
}

// AsInt extracts int from arbitrary config map value.
func AsInt(m map[string]any, key string, def int) int {
	if m == nil {
		return def
	}
	v, ok := m[key]
	if !ok || v == nil {
		return def
	}
	switch n := v.(type) {
	case int:
		return n
	case int64:
		return int(n)
	case float64:
		if math.IsNaN(n) || math.IsInf(n, 0) || n > math.MaxInt32*math.MaxInt32 || n < -math.MaxInt32*math.MaxInt32 {
			return def
		}
		return int(n)
	case json.Number:
		if parsed, err := n.Int64(); err == nil {
			return int(parsed)
		}
	case string:
		if parsed, err := strconv.Atoi(strings.TrimSpace(n)); err == nil {
			return parsed
		}
	}
	return def
}

// AsFloat extracts float64 from arbitrary config map value.
func AsFloat(m map[string]any, key string, def float64) float64 {
	if m == nil {
		return def
	}
	v, ok := m[key]
	if !ok || v == nil {
		return def
	}
	switch n := v.(type) {
	case float64:
		if math.IsNaN(n) || math.IsInf(n, 0) {
			return def
		}
		return n
	case int:
		return float64(n)
	case int64:
		return float64(n)
	case json.Number:
		if parsed, err := n.Float64(); err == nil && !math.IsNaN(parsed) && !math.IsInf(parsed, 0) {
			return parsed
		}
	case string:
		if parsed, err := strconv.ParseFloat(strings.TrimSpace(n), 64); err == nil && !math.IsNaN(parsed) && !math.IsInf(parsed, 0) {
			return parsed
		}
	}
	return def
}

// SplitLines splits textarea value into trimmed non-empty lines.
func SplitLines(raw string) []string {
	var out []string
	for _, line := range strings.Split(strings.ReplaceAll(raw, "\r\n", "\n"), "\n") {
		if s := strings.TrimSpace(line); s != "" {
			out = append(out, s)
		}
	}
	return out
}

// SplitCSV splits comma/newline separated values into trimmed non-empty tokens.
func SplitCSV(raw string) []string {
	var out []string
	repl := strings.NewReplacer("\r\n", ",", "\n", ",", "，", ",", ";", ",")
	for _, seg := range strings.Split(repl.Replace(raw), ",") {
		if s := strings.TrimSpace(seg); s != "" {
			out = append(out, s)
		}
	}
	return out
}
