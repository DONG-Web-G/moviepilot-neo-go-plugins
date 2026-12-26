package bencode

import (
	"crypto/sha1"
	"encoding/hex"
	"errors"
	"strconv"
)

// maxDepth 限制 bencode 嵌套深度，避免恶意构造的深层列表/字典栈溢出。
const maxDepth = 128

// ExtractInfoHash parses a .torrent file and computes its lowercase SHA-1 info_hash.
func ExtractInfoHash(data []byte) (string, string, error) {
	if len(data) == 0 || data[0] != 'd' {
		return "", "", errors.New("不是有效的 bencode 字典种子文件")
	}
	pos := 1
	var infoBytes []byte
	var name string
	seenInfo := false
	for pos < len(data) && data[pos] != 'e' {
		key, next, err := parseString(data, pos)
		if err != nil {
			return "", "", err
		}
		pos = next
		valStart := pos
		valEnd, err := skipValue(data, pos, 0)
		if err != nil {
			return "", "", err
		}
		if key == "info" {
			if seenInfo {
				return "", "", errors.New("种子存在重复的 info 字典")
			}
			seenInfo = true
			if valEnd <= valStart || data[valStart] != 'd' {
				return "", "", errors.New("种子的 info 不是字典")
			}
			infoBytes = data[valStart:valEnd]
			name = extractInfoName(infoBytes)
		}
		pos = valEnd
	}
	// 顶层字典必须正确闭合且没有尾部垃圾数据。
	if pos >= len(data) || data[pos] != 'e' {
		return "", "", errors.New("bencode 顶层字典未闭合")
	}
	if pos+1 != len(data) {
		return "", "", errors.New("bencode 种子尾部存在多余数据")
	}
	if len(infoBytes) == 0 {
		return "", "", errors.New("种子缺少 info 字典")
	}
	sum := sha1.Sum(infoBytes)
	return hex.EncodeToString(sum[:]), name, nil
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
