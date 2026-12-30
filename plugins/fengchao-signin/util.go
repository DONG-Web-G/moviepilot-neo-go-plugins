package main

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math"
	"math/big"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

var (
	reBonus       = regexp.MustCompile(`^\d{1,34}(\.\d{1,4})?$`)
	reStrictPosID = regexp.MustCompile(`^[1-9]\d*$`)
	reHexUUID     = regexp.MustCompile(`^[0-9a-fA-F]{32}$`)
)

// pyTruthy 模拟 Python 的真值判断（用于上游 `value or ...` 语义）。
func pyTruthy(v any) bool {
	switch x := v.(type) {
	case nil:
		return false
	case bool:
		return x
	case string:
		return x != ""
	case json.Number:
		f, err := x.Float64()
		if err == nil {
			return f != 0
		}
		return x != ""
	case float64:
		return x != 0
	case float32:
		return x != 0
	case int:
		return x != 0
	case int64:
		return x != 0
	case int32:
		return x != 0
	case uint:
		return x != 0
	case []any:
		return len(x) > 0
	case map[string]any:
		return len(x) > 0
	default:
		return true
	}
}

// pyStr 近似 Python str()，用于错误信息与文本字段。
func pyStr(v any) string {
	switch x := v.(type) {
	case nil:
		return "None"
	case string:
		return x
	case bool:
		if x {
			return "True"
		}
		return "False"
	case json.Number:
		// 上游 requests.json() 用 Python json.loads：含小数点或指数的数值解析为 float，
		// str(float) 会规范化尾零与指数（如 5.50→"5.5"、1e3→"1000.0"）；纯整数文本按 int 原样输出。
		s := x.String()
		if strings.ContainsAny(s, ".eE") {
			if f, err := x.Float64(); err == nil {
				return pyFloatStr(f)
			}
		}
		return s
	case float64:
		return pyFloatStr(x)
	case float32:
		return pyFloatStr(float64(x))
	case int:
		return strconv.Itoa(x)
	case int64:
		return strconv.FormatInt(x, 10)
	case int32:
		return strconv.FormatInt(int64(x), 10)
	case uint:
		return strconv.FormatUint(uint64(x), 10)
	case []byte:
		return string(x)
	default:
		return fmt.Sprintf("%v", v)
	}
}

// pyFloatStr 近似 Python repr/str(float)：
//   - NaN/Inf 输出 nan/inf/-inf；
//   - -0.0 保留符号输出 "-0.0"；
//   - 1e-4 <= |f| < 1e16 使用定点表示（整数值保留 ".0"，其余使用最短往返小数）；
//   - |f| >= 1e16 或 0 < |f| < 1e-4 使用科学计数法（指数至少两位且带符号，如 1e-05、1e+16）。
//
// 不能直接用 strconv.FormatFloat(f, 'g', -1, 64)：Go 的最短 'g' 在十进制指数 >= 6 时
// 就切换为科学计数法，而 Python 在 |f| < 1e16 时始终使用定点表示。该差异会把
// 1234567.89 变成 "1.23456789e+06"，与上游 _safe_bonus 的 Decimal(38,4) 校验不兼容。
func pyFloatStr(f float64) string {
	if math.IsNaN(f) {
		return "nan"
	}
	if math.IsInf(f, 1) {
		return "inf"
	}
	if math.IsInf(f, -1) {
		return "-inf"
	}
	if f == 0 {
		if math.Signbit(f) {
			return "-0.0"
		}
		return "0.0"
	}
	abs := math.Abs(f)
	if abs >= 1e-4 && abs < 1e16 {
		if f == math.Trunc(f) {
			return strconv.FormatFloat(f, 'f', 1, 64)
		}
		return strconv.FormatFloat(f, 'f', -1, 64)
	}
	return strconv.FormatFloat(f, 'e', -1, 64)
}

// pyStrOrEmpty 对应 Python 的 str(value or "")。
func pyStrOrEmpty(v any) string {
	if !pyTruthy(v) {
		return ""
	}
	return pyStr(v)
}

// pyFloat 模拟 Python float() 的常用输入（bool/int/float/json.Number/数字字符串）。
func pyFloat(v any) (float64, bool) {
	switch x := v.(type) {
	case nil:
		return 0, false
	case bool:
		if x {
			return 1, true
		}
		return 0, true
	case float64:
		return x, true
	case float32:
		return float64(x), true
	case int:
		return float64(x), true
	case int64:
		return float64(x), true
	case int32:
		return float64(x), true
	case uint:
		return float64(x), true
	case json.Number:
		f, err := x.Float64()
		return f, err == nil
	case string:
		s := strings.TrimSpace(x)
		if s == "" {
			return 0, false
		}
		f, err := strconv.ParseFloat(s, 64)
		if err != nil {
			return 0, false
		}
		return f, true
	default:
		return 0, false
	}
}

// pyInt 模拟 Python int() 的常用输入。
func pyInt(v any) (int64, bool) {
	switch x := v.(type) {
	case nil:
		return 0, false
	case bool:
		if x {
			return 1, true
		}
		return 0, true
	case int:
		return int64(x), true
	case int64:
		return x, true
	case int32:
		return int64(x), true
	case uint:
		return int64(x), true
	case json.Number:
		if i, err := x.Int64(); err == nil {
			return i, true
		}
		f, err := x.Float64()
		if err != nil {
			return 0, false
		}
		return floatToInt64(f)
	case float64:
		return floatToInt64(x)
	case float32:
		return floatToInt64(float64(x))
	case string:
		s := strings.TrimSpace(x)
		i, err := strconv.ParseInt(s, 10, 64)
		if err != nil {
			return 0, false
		}
		return i, true
	default:
		return 0, false
	}
}

// floatToInt64 按 Python int(float) 的截断语义转换，并在超出 int64 范围时钳制到边界，
// 避免 Go 对越界浮点的实现相关转换把 1e300 变成 MinInt64（上游 Python 会得到大整数，
// 随后 _safe_config_int 截断到最大值）。
func floatToInt64(f float64) (int64, bool) {
	if math.IsNaN(f) || math.IsInf(f, 0) {
		return 0, false
	}
	if f >= float64(math.MaxInt64) {
		return math.MaxInt64, true
	}
	if f <= float64(math.MinInt64) {
		return math.MinInt64, true
	}
	return int64(f), true
}

func clampInt(v, minimum, maximum int) int {
	if v < minimum {
		return minimum
	}
	if maximum >= minimum && v > maximum {
		return maximum
	}
	return v
}

// safeConfigInt 对应上游 _safe_config_int：解析失败用默认值，随后按上下限截断。
func safeConfigInt(value any, def, minimum, maximum int) int {
	parsed, ok := pyInt(value)
	if !ok {
		return clampInt(def, minimum, maximum)
	}
	// 防止极端大值溢出 Go int。
	if parsed > int64(math.MaxInt) {
		parsed = int64(math.MaxInt)
	}
	if parsed < int64(math.MinInt) {
		parsed = int64(math.MinInt)
	}
	return clampInt(int(parsed), minimum, maximum)
}

// safeConfigBool 对应上游 _safe_config_bool：仅 bool 与特定字符串被识别，其余返回默认值。
func safeConfigBool(value any, def bool) bool {
	switch x := value.(type) {
	case bool:
		return x
	case string:
		switch strings.ToLower(strings.TrimSpace(x)) {
		case "1", "true", "yes", "on":
			return true
		case "0", "false", "no", "off":
			return false
		}
	}
	return def
}

// safeNonnegativeInt 对应上游 _safe_nonnegative_int（NaN/Infinity/负数归一化为 0）。
func safeNonnegativeInt(value any) int {
	if !pyTruthy(value) {
		return 0
	}
	f, ok := pyFloat(value)
	if !ok || math.IsNaN(f) || math.IsInf(f, 0) {
		return 0
	}
	if f <= 0 {
		return 0
	}
	if f >= math.MaxInt {
		return math.MaxInt
	}
	return int(f)
}

// safeNonnegativeInt64 对强类型 int64 执行非负归一化（对应上游 _safe_nonnegative_int）。
func safeNonnegativeInt64(value int64) int64 {
	if value < 0 {
		return 0
	}
	return value
}

// safeNonnegativeIntValue 对强类型 int 执行非负归一化（对应上游 _safe_nonnegative_int）。
func safeNonnegativeIntValue(value int) int {
	if value < 0 {
		return 0
	}
	return value
}

// safePositiveInt 对应上游严格的正整数标识解析（webhook 账号绑定）。
func safePositiveInt(value any) int {
	switch x := value.(type) {
	case bool:
		return 0
	case json.Number:
		s := strings.TrimSpace(x.String())
		if reStrictPosID.MatchString(s) {
			i, err := strconv.Atoi(s)
			if err == nil {
				return i
			}
		}
		return 0
	case string:
		s := strings.TrimSpace(x)
		if reStrictPosID.MatchString(s) {
			i, err := strconv.Atoi(s)
			if err == nil {
				return i
			}
		}
		return 0
	case int:
		if x > 0 {
			return x
		}
	case int64:
		if x > 0 {
			return int(x)
		}
	case int32:
		if x > 0 {
			return int(x)
		}
	case uint:
		if x > 0 {
			return int(x)
		}
	case float64:
		// 宿主 JSON 解码得到的整数可能表现为 float64；仅接受正整数值。
		if x > 0 && x == math.Trunc(x) && x < float64(math.MaxInt) {
			return int(x)
		}
	case float32:
		f := float64(x)
		if f > 0 && f == math.Trunc(f) && f < float64(math.MaxInt) {
			return int(f)
		}
	}
	return 0
}

// safeUUID4 对应上游 _safe_uuid4：仅接受 version 4 的 UUID 并返回规范小写字符串。
func safeUUID4(value any) string {
	text := strings.TrimSpace(pyStr(value))
	if text == "" {
		return ""
	}
	lower := strings.ToLower(text)
	lower = strings.TrimPrefix(lower, "urn:uuid:")
	if strings.HasPrefix(lower, "{") && strings.HasSuffix(lower, "}") {
		lower = strings.TrimSuffix(strings.TrimPrefix(lower, "{"), "}")
	}
	hexStr := strings.ReplaceAll(lower, "-", "")
	if !reHexUUID.MatchString(hexStr) {
		return ""
	}
	// 第 13 个十六进制字符是版本号。
	if hexStr[12] != '4' {
		return ""
	}
	return hexStr[0:8] + "-" + hexStr[8:12] + "-" + hexStr[12:16] + "-" + hexStr[16:20] + "-" + hexStr[20:32]
}

// newUUID4 生成随机 version 4 UUID。
func newUUID4() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		// 极端情况下退化为时间派生值，仍保证 version/variant 位合法。
		now := time.Now().UnixNano()
		for i := 0; i < 8; i++ {
			b[i] = byte(now >> uint(8*i))
		}
		b[8] = byte(now >> 32)
	}
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

func randomHex(n int) string {
	if n <= 0 {
		return ""
	}
	b := make([]byte, (n+1)/2)
	if _, err := rand.Read(b); err != nil {
		now := time.Now().UnixNano()
		for i := range b {
			b[i] = byte(now >> uint((i%8)*8))
		}
	}
	return hex.EncodeToString(b)[:n]
}

// safeBonus 对应上游 _safe_bonus：限制为论坛 Decimal(38,4) 可接受的非负有限数字符串。
func safeBonus(value any) string {
	text := strings.TrimSpace(pyStrOrEmpty(value))
	if text == "" {
		text = "0"
	}
	if !reBonus.MatchString(text) {
		return "0"
	}
	return text
}

// formatReward 对应上游 _format_reward：
//
//	num = float(value)
//	if num == int(num): return str(int(num))
//	return f'{round(num, 3):g}'
//
// 整数（包括超出 int64 的浮点整数）输出精确十进制整数，不走科学计数法；其余先按二进制浮点的
// 精确值做 round(num, 3)（十进制、ties-to-even，不能写成 f*1000 再舍入），再按 Python :g 的
// 默认 6 位有效数字规则格式化（指数 < -4 或 >= 6 时用指数形式，去尾零）。
func formatReward(value any) string {
	if value == nil {
		return "—"
	}
	f, ok := pyFloat(value)
	if !ok {
		return pyStr(value)
	}
	if math.IsNaN(f) || math.IsInf(f, 0) {
		return pyStr(value)
	}
	if f == math.Trunc(f) {
		return exactFloatInteger(f)
	}
	// strconv.FormatFloat 按精确十进制值正确舍入（ties-to-even）：1.2345→"1.234"、1.0005→"1.000"。
	// 回读为 float64 后即 Python round() 返回的二进制浮点；再按 :g 的 6 位有效数字输出。
	rounded, err := strconv.ParseFloat(strconv.FormatFloat(f, 'f', 3, 64), 64)
	if err != nil {
		return pyStr(value)
	}
	return strconv.FormatFloat(rounded, 'g', 6, 64)
}

// exactFloatInteger 把有限且无小数部分的 float64 转为精确十进制整数，对应 Python str(int(num))。
func exactFloatInteger(f float64) string {
	if f == 0 {
		return "0" // -0.0 与 0.0 同输出 "0"
	}
	if math.Abs(f) < 1<<53 {
		return strconv.FormatInt(int64(f), 10)
	}
	// 大浮点整数：按 IEEE-754 精确值转 big.Int，避免 Go %g 的科学计数法与 9e15 截断。
	bf := new(big.Float).SetPrec(64).SetFloat64(f)
	if i, _ := bf.Int(nil); i != nil {
		return i.String()
	}
	return strconv.FormatFloat(f, 'f', -1, 64)
}

// formatBytes 对应上游 _format_bytes：int(str(value)) 严格解析，负数/非整数返回 "—"。
func formatBytes(value any) string {
	var text string
	switch x := value.(type) {
	case nil:
		return "—"
	case json.Number:
		text = x.String()
	case string:
		text = x
	case int:
		text = strconv.Itoa(x)
	case int64:
		text = strconv.FormatInt(x, 10)
	case float64:
		// Python json 将 1.0 解码为 float，str(1.0)="1.0" 让 int() 失败，因此返回 "—"。
		text = pyFloatStr(x)
	case bool:
		text = pyStr(x)
	default:
		text = pyStr(x)
	}
	text = strings.TrimSpace(text)
	number, err := strconv.ParseInt(text, 10, 64)
	if err != nil || number < 0 {
		return "—"
	}
	units := []string{"B", "KiB", "MiB", "GiB", "TiB", "PiB"}
	amount := float64(number)
	unit := 0
	for amount >= 1024 && unit < len(units)-1 {
		amount /= 1024
		unit++
	}
	s := fmt.Sprintf("%.2f", amount)
	s = strings.TrimRight(s, "0")
	s = strings.TrimRight(s, ".")
	return s + " " + units[unit]
}

// formatLocalTime 对应上游 _format_local_time：零值返回 "未安排"。
func formatLocalTime(t time.Time, loc *time.Location) string {
	if t.IsZero() {
		return "未安排"
	}
	if loc == nil {
		loc = time.Local
	}
	return t.In(loc).Format("2006-01-02 15:04:05")
}

// truncateRunes 按 Python 字符（Unicode code point）截断。
func truncateRunes(s string, limit int) string {
	if limit <= 0 {
		return ""
	}
	if utf8.RuneCountInString(s) <= limit {
		return s
	}
	runes := []rune(s)
	return string(runes[:limit])
}

// parseTimeFlexible 近似 Python datetime.fromisoformat（支持 T/空格分隔、Z、时区偏移与小数秒）。
func parseTimeFlexible(text string) (time.Time, bool) {
	s := strings.TrimSpace(text)
	if s == "" {
		return time.Time{}, false
	}
	layouts := []string{
		time.RFC3339Nano,
		"2006-01-02T15:04:05.999999999Z07:00",
		"2006-01-02T15:04:05Z07:00",
		"2006-01-02T15:04:05.999999999-0700",
		"2006-01-02T15:04:05-0700",
		"2006-01-02T15:04:05.999999999-07",
		"2006-01-02T15:04:05-07",
		"2006-01-02T15:04:05.999999999",
		"2006-01-02T15:04:05",
		"2006-01-02 15:04:05.999999999Z07:00",
		"2006-01-02 15:04:05Z07:00",
		"2006-01-02 15:04:05.999999999",
		"2006-01-02 15:04:05",
		"2006-01-02T15:04",
		"2006-01-02 15:04",
		"2006-01-02",
	}
	for _, layout := range layouts {
		if t, err := time.Parse(layout, s); err == nil {
			return t, true
		}
	}
	return time.Time{}, false
}

// textHasTimezone 判断 ISO 文本在日期部分之后是否携带 Z 或 ±HH:MM 之类时区标识。
func textHasTimezone(text string) bool {
	s := strings.TrimSpace(text)
	if len(s) <= 10 {
		return false
	}
	rest := s[10:]
	if strings.HasSuffix(strings.ToUpper(rest), "Z") {
		return true
	}
	return strings.ContainsAny(rest, "+-")
}

// formatISO 对应上游 get_page 的 fmt_iso：带时区的 ISO 时间转本地 "YYYY-MM-DD HH:MM"。
func formatISO(value any, loc *time.Location) string {
	if value == nil {
		return "—"
	}
	text := pyStr(value)
	// 上游 `if not value: return "—"`（空串 falsy，纯空格字符串 truthy 并走解析失败截断分支）。
	if !pyTruthy(value) {
		return "—"
	}
	parsed, ok := parseTimeFlexible(text)
	if !ok {
		return truncateRunes(text, 16)
	}
	if loc == nil {
		loc = time.Local
	}
	if textHasTimezone(text) {
		parsed = parsed.In(loc)
	}
	return parsed.Format("2006-01-02 15:04")
}

// formatWebhookTime 对应上游 _format_webhook_time：带时区转本地，无时区/解析失败时按上游回退。
func formatWebhookTime(value any, loc *time.Location, now time.Time) string {
	text := strings.TrimSpace(pyStrOrEmpty(value))
	if loc == nil {
		loc = time.Local
	}
	if parsed, ok := parseTimeFlexible(text); ok {
		if textHasTimezone(text) {
			parsed = parsed.In(loc)
		}
		return parsed.Format("2006-01-02 15:04:05")
	}
	if text != "" {
		return truncateRunes(text, 32)
	}
	return now.In(loc).Format("2006-01-02 15:04:05")
}

// parseCachedTime 对应上游 _identity_refresh_due / _status_refresh_due 的时间解析：无时区视为 UTC。
func parseCachedTime(value any) (time.Time, bool) {
	text := strings.TrimSpace(pyStrOrEmpty(value))
	if text == "" {
		return time.Time{}, false
	}
	parsed, ok := parseTimeFlexible(text)
	if !ok {
		return time.Time{}, false
	}
	if textHasTimezone(text) {
		return parsed.UTC(), true
	}
	return time.Date(parsed.Year(), parsed.Month(), parsed.Day(), parsed.Hour(), parsed.Minute(), parsed.Second(), parsed.Nanosecond(), time.UTC), true
}

// formatFloatSeconds 以 Python 的 "%.1f" 形式输出耗时。
func formatFloatSeconds(seconds float64) string {
	return fmt.Sprintf("%.1f", seconds)
}

// isJSONNull 判断原始 JSON 是否为 null。
func isJSONNull(v any) bool {
	return v == nil
}

// cloneJSONMap 通过 JSON 往返深拷贝 map，并将数字统一为 json.Number，避免跨 goroutine 共享可变状态。
func cloneJSONMap(m map[string]any) map[string]any {
	if m == nil {
		return nil
	}
	raw, err := json.Marshal(m)
	if err != nil {
		out := make(map[string]any, len(m))
		for k, v := range m {
			out[k] = v
		}
		return out
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var out map[string]any
	if err := dec.Decode(&out); err != nil {
		return nil
	}
	if out == nil {
		out = map[string]any{}
	}
	return out
}

// asMapSlice 将 JSON 解码产生的 []any 或原生 []map[string]any 统一为 map 切片。
func asMapSlice(v any) []map[string]any {
	switch x := v.(type) {
	case []map[string]any:
		return x
	case []any:
		out := make([]map[string]any, 0, len(x))
		for _, item := range x {
			if m, ok := item.(map[string]any); ok {
				out = append(out, m)
			}
		}
		return out
	default:
		return nil
	}
}

// asMapSliceLimit 先按上游的列表截断语义取前 limit 个原始元素，再过滤非对象元素。
// 上游 _notify_status_transition 使用 qualifications[:30]、radar[:6]、badges[:60]、
// recentCheckIns[:31] 后再过滤 isinstance(item, dict)，与先过滤再截断在数组含非对象
// 元素时结果不同；缓存压缩需保持该顺序。
func asMapSliceLimit(v any, limit int) []map[string]any {
	if limit <= 0 {
		return nil
	}
	switch x := v.(type) {
	case []map[string]any:
		if len(x) > limit {
			x = x[:limit]
		}
		return x
	case []any:
		if len(x) > limit {
			x = x[:limit]
		}
		out := make([]map[string]any, 0, len(x))
		for _, item := range x {
			if m, ok := item.(map[string]any); ok {
				out = append(out, m)
			}
		}
		return out
	default:
		return nil
	}
}
