package objstore

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"
)

// S3Config 是 S3 兼容后端（AWS S3 / MinIO / 其它 SigV4 实现）的连接参数。
//
// 注意：阿里云 OSS **不是** S3 兼容（它用 OSS4-HMAC-SHA256），endpoint 指过去只会 403。
type S3Config struct {
	Endpoint  string // 例如 http://minio:9000 或 https://s3.us-east-1.amazonaws.com
	Bucket    string
	Region    string // 默认 us-east-1
	AccessKey string
	SecretKey string
	// PathStyle=true 用 <endpoint>/<bucket>/<key>（MinIO 默认）；false 用虚拟主机 <bucket>.<endpoint>。
	PathStyle bool
	// Now 可注入（签名测试固定时间）。
	Now func() time.Time
	// HTTP 可注入（测试用 httptest.Server 的 client）。
	HTTP *http.Client
}

// S3 是手写 SigV4 的最小对象存储实现（只支持 Put/Get/Delete/Stat）。
//
// 为什么不用 AWS SDK：需求只有四个方法、对象 ≤20MB。SDK 带进来的是重试器、
// 分片上传器、凭据链、endpoint 解析与 60+ 传递依赖；SigV4 的规范短小且可测。
// 代价：不做分片上传、不做 SDK 级重试（对 20MB 上限可接受，写在这里以免误以为有）。
type S3 struct {
	cfg S3Config
}

// NewS3 建 S3 后端（配置不全直接报错，绝不静默回落到本地）。
func NewS3(cfg S3Config) (*S3, error) {
	if strings.TrimSpace(cfg.Endpoint) == "" || strings.TrimSpace(cfg.Bucket) == "" ||
		strings.TrimSpace(cfg.AccessKey) == "" || strings.TrimSpace(cfg.SecretKey) == "" {
		return nil, errors.New("objstore: s3 需要 endpoint/bucket/access_key/secret_key")
	}
	if cfg.Region == "" {
		cfg.Region = "us-east-1"
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.HTTP == nil {
		// 默认 Transport 必须挂 SafeDialContext：校验时解析一次、拨号时又解析一次
		// 就是 DNS 重绑定（TTL=0 即可穿过）。Proxy=nil 也一样重要：走代理等于绕过拨号校验。
		cfg.HTTP = &http.Client{Timeout: 30 * time.Second, Transport: &http.Transport{
			Proxy:                 nil,
			DialContext:           SafeDialContext,
			TLSHandshakeTimeout:   10 * time.Second,
			ResponseHeaderTimeout: 30 * time.Second,
			MaxIdleConnsPerHost:   4,
		}}
	}
	return &S3{cfg: cfg}, nil
}

// objectURL 按 path-style / virtual-host 拼出对象 URL。
func (s *S3) objectURL(key string) string {
	base := strings.TrimRight(s.cfg.Endpoint, "/")
	if s.cfg.PathStyle {
		return base + "/" + s.cfg.Bucket + "/" + escapePath(key)
	}
	// 虚拟主机风格：把 bucket 塞进 host。
	if i := strings.Index(base, "://"); i > 0 {
		scheme, rest := base[:i+3], base[i+3:]
		return scheme + s.cfg.Bucket + "." + rest + "/" + escapePath(key)
	}
	return base + "/" + s.cfg.Bucket + "/" + escapePath(key)
}

// escapePath 按 SigV4 的 canonical URI 规则逐字节编码 key：
// 保留 `A-Za-z0-9-_.~` 与路径分隔符 `/`，其余（含中文、空格、`+`、`%`、括号）一律大写 %XX。
//
// 只转义空格是错的：中文/`+`/`%` 会让「实际请求路径」与「签名用的 canonical URI」不一致，
// 表现为莫名的 SignatureDoesNotMatch（403）。
func escapePath(key string) string {
	var b strings.Builder
	for i := 0; i < len(key); i++ {
		c := key[i]
		switch {
		case c >= 'A' && c <= 'Z', c >= 'a' && c <= 'z', c >= '0' && c <= '9',
			c == '-', c == '_', c == '.', c == '~', c == '/':
			b.WriteByte(c)
		default:
			b.WriteString(fmt.Sprintf("%%%02X", c))
		}
	}
	return b.String()
}

// Put 上传对象（单次 PUT；对象上限由调用方保证）。
func (s *S3) Put(ctx context.Context, key string, r io.Reader, size int64, contentType string) (Meta, error) {
	if err := ValidateKey(key); err != nil {
		return Meta{}, err
	}
	// 必须先把内容读进内存：SigV4 要 payload 的 SHA-256（流式需要 chunked 签名，不值得）。
	data, err := io.ReadAll(io.LimitReader(r, MaxObjectBytes+1))
	if err != nil {
		return Meta{}, err
	}
	if int64(len(data)) > MaxObjectBytes {
		return Meta{}, ErrTooLarge
	}
	if size >= 0 && size != int64(len(data)) {
		return Meta{}, fmt.Errorf("objstore: size 不匹配（声明 %d 实际 %d）", size, len(data))
	}
	sum := sha256.Sum256(data)
	req, err := s.signedRequest(ctx, http.MethodPut, key, data, contentType)
	if err != nil {
		return Meta{}, err
	}
	res, err := s.cfg.HTTP.Do(req)
	if err != nil {
		return Meta{}, err
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode >= 300 {
		raw, _ := io.ReadAll(io.LimitReader(res.Body, 512))
		return Meta{}, fmt.Errorf("objstore: s3 put %d: %s", res.StatusCode, strings.TrimSpace(string(raw)))
	}
	return Meta{Key: key, Size: int64(len(data)), SHA256: hex.EncodeToString(sum[:]), ContentType: contentType}, nil
}

// Get 下载对象（404 → ErrNotFound）。
func (s *S3) Get(ctx context.Context, key string) (io.ReadCloser, Meta, error) {
	if err := ValidateKey(key); err != nil {
		return nil, Meta{}, err
	}
	req, err := s.signedRequest(ctx, http.MethodGet, key, nil, "")
	if err != nil {
		return nil, Meta{}, err
	}
	res, err := s.cfg.HTTP.Do(req)
	if err != nil {
		return nil, Meta{}, err
	}
	if res.StatusCode == http.StatusNotFound {
		_ = res.Body.Close()
		return nil, Meta{}, ErrNotFound
	}
	if res.StatusCode >= 300 {
		raw, _ := io.ReadAll(io.LimitReader(res.Body, 512))
		_ = res.Body.Close()
		return nil, Meta{}, fmt.Errorf("objstore: s3 get %d: %s", res.StatusCode, strings.TrimSpace(string(raw)))
	}
	// **不要**把 ETag 当 SHA256：单段上传的 ETag 是 MD5（多段是 "md5-N"），
	// 填进 SHA256 字段就是在说谎（任何比对/展示都会错）。要真哈希就边读边算。
	return res.Body, Meta{Key: key, Size: res.ContentLength,
		ContentType: res.Header.Get("Content-Type")}, nil
}

// Delete 删除对象（不存在也返回 nil：删除是幂等的）。
func (s *S3) Delete(ctx context.Context, key string) error {
	if err := ValidateKey(key); err != nil {
		return err
	}
	req, err := s.signedRequest(ctx, http.MethodDelete, key, nil, "")
	if err != nil {
		return err
	}
	res, err := s.cfg.HTTP.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode >= 300 && res.StatusCode != http.StatusNotFound {
		return fmt.Errorf("objstore: s3 delete %d", res.StatusCode)
	}
	return nil
}

// Stat 查对象元信息（HEAD）。
func (s *S3) Stat(ctx context.Context, key string) (Meta, error) {
	if err := ValidateKey(key); err != nil {
		return Meta{}, err
	}
	req, err := s.signedRequest(ctx, http.MethodHead, key, nil, "")
	if err != nil {
		return Meta{}, err
	}
	res, err := s.cfg.HTTP.Do(req)
	if err != nil {
		return Meta{}, err
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode == http.StatusNotFound {
		return Meta{}, ErrNotFound
	}
	if res.StatusCode >= 300 {
		return Meta{}, fmt.Errorf("objstore: s3 head %d", res.StatusCode)
	}
	// 同 Get：ETag 是 MD5，不能冒充 SHA256（保持空，由需要哈希的调用方自己算）。
	return Meta{Key: key, Size: res.ContentLength,
		ContentType: res.Header.Get("Content-Type")}, nil
}

// ListLimit 列出前缀下的对象（ListObjectsV2）。limit<=0 表示不限量。
//
// truncated=true 表示「还有更多，但已经给够 limit 了」——调用方据此显示 1000+，
// 而不是把整个桶翻一遍（10 万对象 ≈ 100 次分页）。
func (s *S3) ListLimit(ctx context.Context, prefix string, limit int) ([]Meta, bool, error) {
	out := []Meta{}
	token := ""
	for {
		// 上一页刚好填满 limit 且还有更多：直接收口，别在下一轮算出 max-keys=0（非法请求）。
		if limit > 0 && len(out) >= limit {
			return out, true, nil
		}
		maxKeys := 1000
		if limit > 0 && limit-len(out) < maxKeys {
			maxKeys = limit - len(out)
		}
		q := map[string][]string{"list-type": {"2"}, "max-keys": {strconv.Itoa(maxKeys)}}
		if prefix != "" {
			q["prefix"] = []string{prefix}
		}
		if token != "" {
			q["continuation-token"] = []string{token}
		}
		// 手工拼 query（用 SigV4 的 awsEscape）：url.Values.Encode 会把空格编成 '+'，
		// 与 canonical query 的 %20 不一致 → 签名校验失败。
		u := s.bucketURL() + "?" + canonicalQueryString(q)
		req, err := s.signedURL(ctx, http.MethodGet, u, nil, "")
		if err != nil {
			return nil, false, err
		}
		res, err := s.cfg.HTTP.Do(req)
		if err != nil {
			return nil, false, err
		}
		raw, rerr := io.ReadAll(io.LimitReader(res.Body, 8<<20))
		_ = res.Body.Close()
		if res.StatusCode >= 300 {
			return nil, false, fmt.Errorf("objstore: s3 list %d: %s", res.StatusCode, strings.TrimSpace(string(raw)))
		}
		if rerr != nil {
			return nil, false, rerr
		}
		var page struct {
			Contents []struct {
				Key  string `xml:"Key"`
				Size int64  `xml:"Size"`
			} `xml:"Contents"`
			IsTruncated           bool   `xml:"IsTruncated"`
			NextContinuationToken string `xml:"NextContinuationToken"`
		}
		if err := xml.Unmarshal(raw, &page); err != nil {
			return nil, false, fmt.Errorf("objstore: s3 list 响应解析失败: %w", err)
		}
		for _, c := range page.Contents {
			out = append(out, Meta{Key: c.Key, Size: c.Size})
			if limit > 0 && len(out) > limit {
				return out[:limit], true, nil
			}
		}
		if !page.IsTruncated || page.NextContinuationToken == "" {
			return out, false, nil
		}
		token = page.NextContinuationToken
	}
}

// Walk 流式遍历：每页（最多 1000 条）拉完就逐条回调，不再把清单追加进大切片。
func (s *S3) Walk(ctx context.Context, prefix string, fn func(Meta) error) error {
	token := ""
	for {
		q := map[string][]string{"list-type": {"2"}, "max-keys": {"1000"}}
		if prefix != "" {
			q["prefix"] = []string{prefix}
		}
		if token != "" {
			q["continuation-token"] = []string{token}
		}
		u := s.bucketURL() + "?" + canonicalQueryString(q)
		req, err := s.signedURL(ctx, http.MethodGet, u, nil, "")
		if err != nil {
			return err
		}
		res, err := s.cfg.HTTP.Do(req)
		if err != nil {
			return err
		}
		raw, rerr := io.ReadAll(io.LimitReader(res.Body, 8<<20))
		_ = res.Body.Close()
		if res.StatusCode >= 300 {
			return fmt.Errorf("objstore: s3 list %d: %s", res.StatusCode, strings.TrimSpace(string(raw)))
		}
		if rerr != nil {
			return rerr
		}
		var page struct {
			Contents []struct {
				Key  string `xml:"Key"`
				Size int64  `xml:"Size"`
			} `xml:"Contents"`
			IsTruncated           bool   `xml:"IsTruncated"`
			NextContinuationToken string `xml:"NextContinuationToken"`
		}
		if err := xml.Unmarshal(raw, &page); err != nil {
			return fmt.Errorf("objstore: s3 list 响应解析失败: %w", err)
		}
		for _, c := range page.Contents {
			if err := ctx.Err(); err != nil {
				return err
			}
			if err := fn(Meta{Key: c.Key, Size: c.Size}); err != nil {
				return err
			}
		}
		if !page.IsTruncated || page.NextContinuationToken == "" {
			return nil
		}
		token = page.NextContinuationToken
	}
}

// bucketURL 是桶根 URL（path-style / virtual-host 两种）。
func (s *S3) bucketURL() string {
	base := strings.TrimRight(s.cfg.Endpoint, "/")
	if s.cfg.PathStyle {
		return base + "/" + s.cfg.Bucket
	}
	if i := strings.Index(base, "://"); i > 0 {
		return base[:i+3] + s.cfg.Bucket + "." + base[i+3:]
	}
	return base + "/" + s.cfg.Bucket
}

// signedRequest 构造带 SigV4 Authorization 的请求。
//
// 规范要点（照 AWS 文档实现，别改顺序）：
//  1. CanonicalRequest = METHOD\nCanonicalURI\nCanonicalQuery\nCanonicalHeaders\nSignedHeaders\nHashedPayload
//  2. StringToSign = ALGORITHM\nTimestamp\nScope\nSHA256(CanonicalRequest)
//  3. SigningKey = HMAC(HMAC(HMAC(HMAC("AWS4"+secret, date), region), service), "aws4_request")
//  4. Authorization = ALGORITHM Credential=ak/scope, SignedHeaders=..., Signature=...
func (s *S3) signedRequest(ctx context.Context, method, key string, payload []byte, contentType string) (*http.Request, error) {
	return s.signedURL(ctx, method, s.objectURL(key), payload, contentType)
}

// signedURL 对任意已拼好的 URL 签名（对象请求与 ListObjectsV2 共用）。
func (s *S3) signedURL(ctx context.Context, method, rawURL string, payload []byte, contentType string) (*http.Request, error) {
	var body io.Reader
	if payload != nil {
		body = bytes.NewReader(payload)
	}
	req, err := http.NewRequestWithContext(ctx, method, rawURL, body)
	if err != nil {
		return nil, err
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	now := s.cfg.Now().UTC()
	amzDate := now.Format("20060102T150405Z")
	dateStamp := now.Format("20060102")
	payloadHash := hexSHA256(payload)
	req.Header.Set("x-amz-date", amzDate)
	req.Header.Set("x-amz-content-sha256", payloadHash)

	// CanonicalURI 用**未转义**的路径（我们只转义了空格，与 S3 的 raw path 语义一致）。
	canonicalURI := req.URL.EscapedPath()
	canonicalQuery := canonicalQueryString(req.URL.Query())

	signed := []string{"host", "x-amz-content-sha256", "x-amz-date"}
	if contentType != "" {
		signed = append(signed, "content-type")
	}
	sort.Strings(signed)
	var canonicalHeaders strings.Builder
	for _, h := range signed {
		v := req.Header.Get(h)
		if h == "host" {
			v = req.URL.Host
		}
		canonicalHeaders.WriteString(h + ":" + strings.TrimSpace(v) + "\n")
	}
	signedHeaders := strings.Join(signed, ";")

	canonicalRequest := strings.Join([]string{
		method, canonicalURI, canonicalQuery, canonicalHeaders.String(), signedHeaders, payloadHash,
	}, "\n")
	scope := dateStamp + "/" + s.cfg.Region + "/s3/aws4_request"
	stringToSign := strings.Join([]string{
		"AWS4-HMAC-SHA256", amzDate, scope, hexSHA256([]byte(canonicalRequest)),
	}, "\n")
	key0 := hmacSHA256([]byte("AWS4"+s.cfg.SecretKey), dateStamp)
	key1 := hmacSHA256(key0, s.cfg.Region)
	key2 := hmacSHA256(key1, "s3")
	key3 := hmacSHA256(key2, "aws4_request")
	signature := hex.EncodeToString(hmacSHA256(key3, stringToSign))

	req.Header.Set("Authorization", fmt.Sprintf(
		"AWS4-HMAC-SHA256 Credential=%s/%s, SignedHeaders=%s, Signature=%s",
		s.cfg.AccessKey, scope, signedHeaders, signature))
	return req, nil
}

// canonicalQueryString 按 key 排序并用 %XX 转义（SigV4 要求）。
func canonicalQueryString(q map[string][]string) string {
	if len(q) == 0 {
		return ""
	}
	keys := make([]string, 0, len(q))
	for k := range q {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var b strings.Builder
	for _, k := range keys {
		vals := append([]string{}, q[k]...)
		sort.Strings(vals)
		for _, v := range vals {
			if b.Len() > 0 {
				b.WriteByte('&')
			}
			b.WriteString(awsEscape(k) + "=" + awsEscape(v))
		}
	}
	return b.String()
}

// awsEscape 是 SigV4 的 URI 编码（不转义 A-Za-z0-9-_.~，空格转 %20）。
func awsEscape(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c >= 'A' && c <= 'Z', c >= 'a' && c <= 'z', c >= '0' && c <= '9',
			c == '-', c == '_', c == '.', c == '~':
			b.WriteByte(c)
		default:
			b.WriteString(fmt.Sprintf("%%%02X", c))
		}
	}
	return b.String()
}

func hexSHA256(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func hmacSHA256(key []byte, data string) []byte {
	m := hmac.New(sha256.New, key)
	m.Write([]byte(data))
	return m.Sum(nil)
}
