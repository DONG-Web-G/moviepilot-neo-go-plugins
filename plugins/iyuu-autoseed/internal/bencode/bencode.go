package bencode

import (
	"crypto/sha1"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"strconv"
)

// maxDepth 限制 bencode 嵌套深度，避免恶意构造的深层列表/字典栈溢出。
const maxDepth = 128

// ExtractInfoHashes parses a .torrent file and returns the v1 SHA-1 hash (when
// the info dictionary contains v1 pieces) and the BEP-52 v2 SHA-256 hash (when
// the info dictionary contains file tree and meta version=2). Pure v2 torrents
// return an empty v1 hash; hybrid torrents return both.
func ExtractInfoHashes(data []byte) (string, string, string, error) {
	if len(data) == 0 || data[0] != 'd' {
		return "", "", "", errors.New("不是有效的 bencode 字典种子文件")
	}
	pos := 1
	var infoBytes []byte
	var name string
	seenInfo := false
	for pos < len(data) && data[pos] != 'e' {
		key, next, err := parseString(data, pos)
		if err != nil {
			return "", "", "", err
		}
		pos = next
		valStart := pos
		valEnd, err := skipValue(data, pos, 0)
		if err != nil {
			return "", "", "", err
		}
		if key == "info" {
			if seenInfo {
				return "", "", "", errors.New("种子存在重复的 info 字典")
			}
			seenInfo = true
			if valEnd <= valStart || data[valStart] != 'd' {
				return "", "", "", errors.New("种子的 info 不是字典")
			}
			infoBytes = data[valStart:valEnd]
			name = extractInfoName(infoBytes)
		}
		pos = valEnd
	}
	if pos >= len(data) || data[pos] != 'e' {
		return "", "", "", errors.New("bencode 顶层字典未闭合")
	}
	if pos+1 != len(data) {
		return "", "", "", errors.New("bencode 种子尾部存在多余数据")
	}
	if len(infoBytes) == 0 {
		return "", "", "", errors.New("种子缺少 info 字典")
	}
	hasPieces, hasFileTree, metaVersion2, ferr := infoHashFlags(infoBytes)
	if ferr != nil {
		return "", "", "", ferr
	}
	if metaVersion2 && !hasFileTree {
		return "", "", "", errors.New("info 声明 meta version=2 但缺少 file tree")
	}
	useV2 := hasFileTree && metaVersion2
	// 兼容旧行为：未声明 BEP-52 v2 的 info 一律按 v1 计算 SHA-1（即使缺少
	// pieces，也交给调用方按原逻辑校验）；纯 v2（声明 meta version=2）不再
	// 伪造 v1 SHA-1 摘要，避免把 v2 info 当成 v1 种子接受。
	useV1 := hasPieces || !useV2
	v1Hex := ""
	if useV1 {
		v1 := sha1.Sum(infoBytes)
		v1Hex = hex.EncodeToString(v1[:])
	}
	v2Hex := ""
	if useV2 {
		v2 := sha256.Sum256(infoBytes)
		v2Hex = hex.EncodeToString(v2[:])
	}
	return v1Hex, v2Hex, name, nil
}

// ExtractInfoHash parses a .torrent file and computes its lowercase SHA-1 info_hash.
func ExtractInfoHash(data []byte) (string, string, error) {
	v1, _, name, err := ExtractInfoHashes(data)
	return v1, name, err
}

// infoHashFlags 扫描 info 字典顶层键，识别 v1 pieces、BEP-52 file tree 与
// meta version=2。重复键或未闭合/尾部冗余视为无效种子，避免歧义结构被
// 当成可校验种子。
func infoHashFlags(info []byte) (hasPieces, hasFileTree, metaVersion2 bool, err error) {
	if len(info) == 0 || info[0] != 'd' {
		return false, false, false, errors.New("info 不是字典")
	}
	pos := 1
	seen := map[string]bool{}
	for pos < len(info) && info[pos] != 'e' {
		key, next, err := parseString(info, pos)
		if err != nil {
			return false, false, false, err
		}
		if seen[key] {
			return false, false, false, errors.New("info 字典存在重复键: " + key)
		}
		seen[key] = true
		pos = next
		valStart := pos
		end, err := skipValue(info, pos, 0)
		if err != nil {
			return false, false, false, err
		}
		switch key {
		case "pieces":
			// BEP-3 要求 pieces 为字节串；必须是单个完整字符串值。
			if _, strEnd, serr := parseString(info, valStart); serr == nil && strEnd == end {
				hasPieces = true
			}
		case "file tree":
			if info[valStart] == 'd' {
				hasFileTree = true
			}
		case "meta version":
			if end-pos >= 3 && info[pos] == 'i' && info[end-1] == 'e' && string(info[pos+1:end-1]) == "2" {
				metaVersion2 = true
			}
		}
		pos = end
	}
	if pos >= len(info) || info[pos] != 'e' {
		return false, false, false, errors.New("info 字典未闭合")
	}
	if pos+1 != len(info) {
		return false, false, false, errors.New("info 字典尾部存在多余数据")
	}
	return hasPieces, hasFileTree, metaVersion2, nil
}

func extractInfoName(info []byte) string {
	if len(info) == 0 || info[0] != 'd' {
		return ""
	}
	pos := 1
	var fallback string
	for pos < len(info) && info[pos] != 'e' {
		key, next, err := parseString(info, pos)
		if err != nil {
			return fallback
		}
		pos = next
		if key == "name.utf-8" {
			val, end, err := parseString(info, pos)
			if err == nil {
				return val
			}
			_ = end
		} else if key == "name" {
			if val, end, err := parseString(info, pos); err == nil {
				fallback = val
				pos = end
				continue
			}
		}
		end, err := skipValue(info, pos, 0)
		if err != nil {
			return fallback
		}
		pos = end
	}
	return fallback
}

func parseString(data []byte, pos int) (string, int, error) {
	colon := pos
	for colon < len(data) && data[colon] != ':' {
		colon++
	}
	if colon >= len(data) {
		return "", pos, errors.New("bencode 字符串缺少冒号")
	}
	raw := string(data[pos:colon])
	if len(raw) == 0 {
		return "", pos, errors.New("bencode 字符串长度为空")
	}
	// 拒绝 "+5"、"-0"、前导零等非规范写法。
	for i := 0; i < len(raw); i++ {
		if raw[i] < '0' || raw[i] > '9' {
			return "", pos, errors.New("无效 bencode 字符串长度")
		}
	}
	if len(raw) > 1 && raw[0] == '0' {
		return "", pos, errors.New("无效 bencode 字符串长度: 前导零")
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n < 0 {
		return "", pos, errors.New("无效 bencode 字符串长度")
	}
	start := colon + 1
	if n > len(data)-start {
		return "", pos, errors.New("bencode 字符串越界")
	}
	end := start + n
	return string(data[start:end]), end, nil
}

func skipValue(data []byte, pos, depth int) (int, error) {
	if depth > maxDepth {
		return pos, errors.New("bencode 嵌套层级过深")
	}
	if pos >= len(data) {
		return pos, errors.New("bencode 提前结束")
	}
	switch data[pos] {
	case 'i':
		end := pos + 1
		if end >= len(data) || data[end] == 'e' {
			return pos, errors.New("bencode 整数为空")
		}
		if data[end] == '-' {
			end++
		}
		digits := 0
		for end < len(data) && data[end] != 'e' {
			if data[end] < '0' || data[end] > '9' {
				return pos, errors.New("bencode 整数包含非法字符")
			}
			digits++
			end++
		}
		if end >= len(data) {
			return pos, errors.New("bencode 整数未闭合")
		}
		if digits == 0 {
			return pos, errors.New("bencode 整数为空")
		}
		return end + 1, nil
	case 'l':
		pos++
		for pos < len(data) && data[pos] != 'e' {
			var err error
			pos, err = skipValue(data, pos, depth+1)
			if err != nil {
				return pos, err
			}
		}
		if pos >= len(data) {
			return pos, errors.New("bencode 列表未闭合")
		}
		return pos + 1, nil
	case 'd':
		pos++
		for pos < len(data) && data[pos] != 'e' {
			var err error
			_, pos, err = parseString(data, pos)
			if err != nil {
				return pos, err
			}
			pos, err = skipValue(data, pos, depth+1)
			if err != nil {
				return pos, err
			}
		}
		if pos >= len(data) {
			return pos, errors.New("bencode 字典未闭合")
		}
		return pos + 1, nil
	default:
		if data[pos] >= '0' && data[pos] <= '9' {
			_, end, err := parseString(data, pos)
			return end, err
		}
		return pos, errors.New("非法 bencode 字节")
	}
}
