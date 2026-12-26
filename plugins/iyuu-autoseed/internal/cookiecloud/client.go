package cookiecloud

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/md5"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"
)

// CookieEntry matches CookieCloud browser cookie JSON format.
type CookieEntry struct {
	Domain         string  `json:"domain"`
	Name           string  `json:"name"`
	Value          string  `json:"value"`
	Path           string  `json:"path,omitempty"`
	Secure         bool    `json:"secure,omitempty"`
	HttpOnly       bool    `json:"httpOnly,omitempty"`
	ExpirationDate float64 `json:"expirationDate,omitempty"`
}

// Payload represents decrypted CookieCloud root object (仅保留插件使用的 cookie_data).
type Payload struct {
	CookieData map[string][]CookieEntry `json:"cookie_data"`
}

// Client fetches cookies from a local or remote CookieCloud server.
type Client struct {
	BaseURL  string
	UUID     string
	Password string
	HTTP     *http.Client
}

// NewClient constructs a CookieCloud client. Defaults BaseURL to local MP CookieCloud.
func NewClient(baseURL, uuid, password string) *Client {
	u := strings.TrimRight(strings.TrimSpace(baseURL), "/")
	if u == "" {
		u = "http://127.0.0.1:13000/cookiecloud"
	}
	if !strings.Contains(u, "://") {
		u = "http://" + u
	}
	return &Client{
		BaseURL:  u,
		UUID:     strings.TrimSpace(uuid),
		Password: strings.TrimSpace(password),
		HTTP:     &http.Client{Timeout: 20 * time.Second},
	}
}

func (c *Client) httpClient() *http.Client {
	if c.HTTP != nil {
		return c.HTTP
	}
	return &http.Client{Timeout: 20 * time.Second}
}

// DeriveKey computes the 16-char CookieCloud passphrase: md5(uuid + "-" + password)[:16].
func DeriveKey(uuid, password string) string {
	sum := md5.Sum([]byte(strings.TrimSpace(uuid) + "-" + strings.TrimSpace(password)))
	return hex.EncodeToString(sum[:])[:16]
}

// Fetch retrieves and decrypts the full CookieCloud payload.
func (c *Client) Fetch(ctx context.Context) (*Payload, error) {
	if c.UUID == "" || c.Password == "" {
		return nil, errors.New("CookieCloud UUID 或 Password 未配置")
	}
	endpoint := fmt.Sprintf("%s/get/%s", c.BaseURL, url.PathEscape(c.UUID))
	bodyBytes, _ := json.Marshal(map[string]string{"password": c.Password})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(bodyBytes))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.httpClient().Do(req)
	if err != nil {
		return nil, fmt.Errorf("请求 CookieCloud 失败: %w", err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode >= 400 {
		return nil, fmt.Errorf("CookieCloud 返回 HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	var root map[string]json.RawMessage
	if err := json.Unmarshal(raw, &root); err != nil {
		return nil, fmt.Errorf("解析 CookieCloud 响应失败: %w", err)
	}
	// 优先使用加密字段；明文分支要求 cookie_data 确实非 null。
	if encRaw, ok := root["encrypted"]; ok && len(encRaw) > 0 && string(encRaw) != "null" {
		var encStr string
		if err := json.Unmarshal(encRaw, &encStr); err != nil {
			return nil, err
		}
		plain, err := DecryptCryptoJSAESCBC(encStr, DeriveKey(c.UUID, c.Password))
		if err != nil {
			return nil, err
		}
		var p Payload
		if err := json.Unmarshal(plain, &p); err != nil {
			return nil, err
		}
		if p.CookieData == nil {
			p.CookieData = map[string][]CookieEntry{}
		}
		return &p, nil
	}
	if plainRaw, ok := root["cookie_data"]; ok && len(plainRaw) > 0 && string(plainRaw) != "null" {
		var p Payload
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		if p.CookieData == nil {
			p.CookieData = map[string][]CookieEntry{}
		}
		return &p, nil
	}
	return nil, errors.New("CookieCloud 响应缺少 cookie_data 或 encrypted")
}

// ExtractDomainCookieString matches cookies belonging to a host/domain from a fetched payload.
// 输出顺序固定（按 Cookie 名排序），同名 Cookie 取最具体域名（域名最长、路径最长）的一条。
func ExtractDomainCookieString(payload *Payload, target string) string {
	if payload == nil || len(payload.CookieData) == 0 {
		return ""
	}
	host := normalizeHost(target)
	if host == "" {
		return ""
	}
	type candidate struct {
		name    string
		value   string
		domain  string
		path    string
		specLvl int
		pathLvl int
	}
	best := make(map[string]candidate)
	// 排序域名键，保证遍历确定性。
	keys := make([]string, 0, len(payload.CookieData))
	for k := range payload.CookieData {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, domainKey := range keys {
		dk := strings.TrimPrefix(strings.ToLower(strings.TrimSpace(domainKey)), ".")
		for _, ck := range payload.CookieData[domainKey] {
			cd := strings.TrimPrefix(strings.ToLower(strings.TrimSpace(ck.Domain)), ".")
			if cd == "" {
				cd = dk
			}
			if !domainMatches(host, cd) {
				continue
			}
			name := strings.TrimSpace(ck.Name)
			if name == "" {
				continue
			}
			cur, exists := best[name]
			cand := candidate{
				name:    name,
				value:   ck.Value,
				domain:  cd,
				path:    ck.Path,
				specLvl: len(cd),
				pathLvl: len(ck.Path),
			}
			if !exists || cand.specLvl > cur.specLvl || (cand.specLvl == cur.specLvl && cand.pathLvl > cur.pathLvl) {
				best[name] = cand
			}
		}
	}
	if len(best) == 0 {
		return ""
	}
	names := make([]string, 0, len(best))
	for n := range best {
		names = append(names, n)
	}
	sort.Strings(names)
	parts := make([]string, 0, len(names))
	for _, n := range names {
		parts = append(parts, fmt.Sprintf("%s=%s", n, best[n].value))
	}
	return strings.Join(parts, "; ")
}

func normalizeHost(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	if !strings.Contains(s, "://") {
		// 兼容 "host:port/path"、"//host:port" 形式（含裸 IPv6）。
		if u, err := url.Parse("//" + strings.TrimPrefix(s, "//")); err == nil && u.Hostname() != "" {
			return strings.Trim(strings.ToLower(u.Hostname()), ".")
		}
	}
	if u, err := url.Parse(s); err == nil && u.Hostname() != "" {
		return strings.Trim(strings.ToLower(u.Hostname()), ".")
	}
	s = strings.TrimPrefix(strings.ToLower(s), ".")
	if idx := strings.IndexByte(s, '/'); idx >= 0 {
		s = s[:idx]
	}
	if idx := strings.LastIndexByte(s, ':'); idx >= 0 && !strings.Contains(s, "]") {
		s = s[:idx]
	}
	return strings.TrimSuffix(s, ".")
}

// domainMatches 按 RFC6265 判定：host 等于 cookieDomain，或为其子域。
// 不再接受反向后缀匹配，避免把父域 Cookie 泄露给兄弟子域。
func domainMatches(host, cookieDomain string) bool {
	if host == "" || cookieDomain == "" {
		return false
	}
	if host == cookieDomain {
		return true
	}
	return strings.HasSuffix(host, "."+cookieDomain)
}

// evpBytesToKey derives 32-byte AES-256 key and 16-byte IV matching OpenSSL / CryptoJS.
func evpBytesToKey(passphrase, salt []byte) (key, iv []byte) {
	var derived []byte
	var prev []byte
	for len(derived) < 48 {
		h := md5.New()
		h.Write(prev)
		h.Write(passphrase)
		h.Write(salt)
		prev = h.Sum(nil)
		derived = append(derived, prev...)
	}
	return derived[:32], derived[32:48]
}

// decodeBase64 兼容标准/无填充/URL-safe 及带换行的 Base64 文本。
func decodeBase64(s string) ([]byte, error) {
	var sb strings.Builder
	for _, r := range s {
		switch r {
		case '\r', '\n', ' ', '\t':
			continue
		}
		sb.WriteRune(r)
	}
	clean := sb.String()
	encodings := []*base64.Encoding{
		base64.StdEncoding, base64.RawStdEncoding, base64.URLEncoding, base64.RawURLEncoding,
	}
	var lastErr error
	for _, enc := range encodings {
		if raw, err := enc.DecodeString(clean); err == nil {
			return raw, nil
		} else {
			lastErr = err
		}
	}
	return nil, fmt.Errorf("Base64 解码失败: %w", lastErr)
}

// DecryptCryptoJSAESCBC decrypts OpenSSL Salted__ AES-256-CBC base64 string.
func DecryptCryptoJSAESCBC(b64, passphrase string) ([]byte, error) {
	raw, err := decodeBase64(b64)
	if err != nil {
		return nil, err
	}
	if len(raw) < 16 || string(raw[:8]) != "Salted__" {
		return nil, errors.New("无效的 CryptoJS Salted__ 密文头")
	}
	salt := raw[8:16]
	ct := raw[16:]
	if len(ct) == 0 || len(ct)%aes.BlockSize != 0 {
		return nil, errors.New("密文长度不是 AES 分组整数倍")
	}
	key, iv := evpBytesToKey([]byte(passphrase), salt)
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	plain := make([]byte, len(ct))
	cipher.NewCBCDecrypter(block, iv).CryptBlocks(plain, ct)
	pad := int(plain[len(plain)-1])
	if pad <= 0 || pad > aes.BlockSize || pad > len(plain) {
		return nil, errors.New("PKCS7 填充无效（密码可能不正确）")
	}
	for i := len(plain) - pad; i < len(plain); i++ {
		if int(plain[i]) != pad {
			return nil, errors.New("PKCS7 填充校验失败")
		}
	}
	return plain[:len(plain)-pad], nil
}
