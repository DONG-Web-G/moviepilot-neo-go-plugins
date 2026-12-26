package cookiecloud

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/md5"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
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

// Payload represents decrypted CookieCloud root object.
type Payload struct {
	CookieData       map[string][]CookieEntry `json:"cookie_data"`
	LocalStorageData map[string]any           `json:"local_storage_data,omitempty"`
	UpdateTime       string                   `json:"update_time,omitempty"`
}

// Client fetches and updates cookies against local or remote CookieCloud server.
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

// GetDomainCookieString builds a "k1=v1; k2=v2" cookie header for the given domain or URL.
func (c *Client) GetDomainCookieString(ctx context.Context, target string) (string, error) {
	payload, err := c.Fetch(ctx)
	if err != nil {
		return "", err
	}
	return ExtractDomainCookieString(payload, target), nil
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

// UpdateDomainCookies 合并更新指定域名的 Cookie 并上传加密后的完整载荷。
// Fetch 失败时直接返回错误：禁止以空载荷覆盖服务端已有数据。
func (c *Client) UpdateDomainCookies(ctx context.Context, domain string, entries []CookieEntry) error {
	if c.UUID == "" || c.Password == "" {
		return errors.New("CookieCloud UUID 或 Password 未配置")
	}
	payload, err := c.Fetch(ctx)
	if err != nil {
		return fmt.Errorf("读取现有 CookieCloud 数据失败，已中止写入以避免覆盖: %w", err)
	}
	if payload.CookieData == nil {
		payload.CookieData = map[string][]CookieEntry{}
	}
	norm := strings.TrimPrefix(strings.ToLower(strings.TrimSpace(normalizeHost(domain))), ".")
	if norm == "" {
		return errors.New("域名不能为空")
	}
	// 合并：按归一化域名键替换同名 Cookie，保留该域名其他 Cookie；
	// 清理仅大小写/前导点不同的重复键。
	merged := make([]CookieEntry, 0, len(entries))
	replaced := make(map[string]bool)
	for _, old := range payload.CookieData[norm] {
		matched := false
		for _, ne := range entries {
			if strings.EqualFold(strings.TrimSpace(old.Name), strings.TrimSpace(ne.Name)) {
				matched = true
				break
			}
		}
		if !matched {
			merged = append(merged, old)
		}
	}
	for _, ne := range entries {
		if !replaced[strings.ToLower(strings.TrimSpace(ne.Name))] {
			merged = append(merged, ne)
			replaced[strings.ToLower(strings.TrimSpace(ne.Name))] = true
		}
	}
	payload.CookieData[norm] = merged
	for k := range payload.CookieData {
		kn := strings.TrimPrefix(strings.ToLower(strings.TrimSpace(k)), ".")
		if kn == norm && k != norm {
			delete(payload.CookieData, k)
		}
	}
	payload.UpdateTime = time.Now().UTC().Format(time.RFC3339)
	plain, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	enc, err := EncryptCryptoJSAESCBC(plain, DeriveKey(c.UUID, c.Password))
	if err != nil {
		return err
	}
	reqBody, err := json.Marshal(map[string]string{
		"uuid":      c.UUID,
		"encrypted": enc,
	})
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.BaseURL+"/update", bytes.NewReader(reqBody))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.httpClient().Do(req)
	if err != nil {
		return fmt.Errorf("上传 CookieCloud 失败: %w", err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode >= 400 {
		return fmt.Errorf("上传 CookieCloud 返回 HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	return nil
}

// ParseCookieHeader parses "a=1; b=2" into CookieEntry slices for a domain.
func ParseCookieHeader(domain, cookieHeader string) []CookieEntry {
	d := strings.TrimPrefix(strings.ToLower(strings.TrimSpace(normalizeHost(domain))), ".")
	if d == "" {
		return nil
	}
	entryDomain := "." + d
	if net.ParseIP(d) != nil {
		// IP 地址不能带前导点作为 Domain。
		entryDomain = d
	}
	var out []CookieEntry
	for _, seg := range strings.Split(cookieHeader, ";") {
		seg = strings.TrimSpace(seg)
		if seg == "" || !strings.Contains(seg, "=") {
			continue
		}
		k, v, _ := strings.Cut(seg, "=")
		k = strings.TrimSpace(k)
		if k == "" {
			continue
		}
		out = append(out, CookieEntry{
			Domain: entryDomain,
			Name:   k,
			Value:  strings.TrimSpace(v),
			Path:   "/",
		})
	}
	return out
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

// EncryptCryptoJSAESCBC encrypts plaintext to OpenSSL Salted__ AES-256-CBC base64 string.
func EncryptCryptoJSAESCBC(plain []byte, passphrase string) (string, error) {
	salt := make([]byte, 8)
	if _, err := rand.Read(salt); err != nil {
		return "", err
	}
	key, iv := evpBytesToKey([]byte(passphrase), salt)
	block, err := aes.NewCipher(key)
	if err != nil {
		return "", err
	}
	padLen := aes.BlockSize - (len(plain) % aes.BlockSize)
	padded := make([]byte, len(plain)+padLen)
	copy(padded, plain)
	for i := len(plain); i < len(padded); i++ {
		padded[i] = byte(padLen)
	}
	ct := make([]byte, len(padded))
	cipher.NewCBCEncrypter(block, iv).CryptBlocks(ct, padded)
	out := make([]byte, 0, 16+len(ct))
	out = append(out, []byte("Salted__")...)
	out = append(out, salt...)
	out = append(out, ct...)
	return base64.StdEncoding.EncodeToString(out), nil
}
