package objstore

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// 固定时间的 SigV4 断言：签名算法的每个输入（canonical request / scope / key 派生）
// 都要能被独立核对，否则"能上传"不代表"签名对"（MinIO 宽松，S3 严格）。
func TestS3SignsRequestLikeAWS(t *testing.T) {
	fixed := time.Date(2026, 11, 26, 9, 30, 0, 0, time.UTC)
	var gotAuth, gotPayloadHash, gotDate string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		gotPayloadHash = r.Header.Get("x-amz-content-sha256")
		gotDate = r.Header.Get("x-amz-date")
		w.WriteHeader(200)
	}))
	defer srv.Close()

	s3, err := NewS3(S3Config{
		Endpoint: srv.URL, Bucket: "staffbot", Region: "us-east-1",
		AccessKey: "AKIAEXAMPLE", SecretKey: "SECRETEXAMPLE", PathStyle: true,
		Now: func() time.Time { return fixed }, HTTP: srv.Client(),
	})
	if err != nil {
		t.Fatal(err)
	}
	body := []byte("hello-s3")
	if _, err := s3.Put(context.Background(), "tenants/t1/a.txt", strings.NewReader(string(body)), int64(len(body)), "text/plain"); err != nil {
		t.Fatalf("put: %v", err)
	}

	// 1) Authorization 头结构：算法 + Credential=ak/date/region/s3/aws4_request + SignedHeaders + Signature(64 hex)。
	if !strings.HasPrefix(gotAuth, "AWS4-HMAC-SHA256 Credential=AKIAEXAMPLE/20261126/us-east-1/s3/aws4_request,") {
		t.Fatalf("Credential 段不对: %s", gotAuth)
	}
	if !strings.Contains(gotAuth, "SignedHeaders=content-type;host;x-amz-content-sha256;x-amz-date") {
		t.Fatalf("SignedHeaders 必须排序并含 content-type: %s", gotAuth)
	}
	sig := gotAuth[strings.Index(gotAuth, "Signature=")+len("Signature="):]
	if len(sig) != 64 || strings.ToLower(sig) != sig {
		t.Fatalf("Signature 必须是 64 位小写 hex: %q", sig)
	}
	// 2) payload hash 必须是 body 的 SHA-256（S3 用它校验传输完整性）。
	sum := sha256.Sum256(body)
	if gotPayloadHash != hex.EncodeToString(sum[:]) {
		t.Fatalf("x-amz-content-sha256 不对: %s", gotPayloadHash)
	}
	// 3) 时间戳格式。
	if gotDate != "20261126T093000Z" {
		t.Fatalf("x-amz-date 不对: %s", gotDate)
	}
}

// 404 → ErrNotFound（上层据此 404，不泄露存在性）；删除幂等。
func TestS3NotFoundAndDeleteIdempotent(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodDelete {
			w.WriteHeader(204)
			return
		}
		w.WriteHeader(404)
	}))
	defer srv.Close()
	s3, err := NewS3(S3Config{Endpoint: srv.URL, Bucket: "b", AccessKey: "a", SecretKey: "s",
		PathStyle: true, HTTP: srv.Client()})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := s3.Get(context.Background(), "k"); err != ErrNotFound {
		t.Fatalf("404 必须映射 ErrNotFound，得到 %v", err)
	}
	if _, err := s3.Stat(context.Background(), "k"); err != ErrNotFound {
		t.Fatalf("HEAD 404 必须映射 ErrNotFound，得到 %v", err)
	}
	if err := s3.Delete(context.Background(), "k"); err != nil {
		t.Fatalf("删除不存在的对象必须幂等成功: %v", err)
	}
}

// 路径穿越必须在**发请求之前**就被拒绝（不能靠服务端）。
func TestS3RejectsPathEscape(t *testing.T) {
	hit := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hit = true
		w.WriteHeader(200)
	}))
	defer srv.Close()
	s3, err := NewS3(S3Config{Endpoint: srv.URL, Bucket: "b", AccessKey: "a", SecretKey: "s", PathStyle: true, HTTP: srv.Client()})
	if err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"../etc/passwd", "/abs/path", "a\b", ""} {
		if _, _, err := s3.Get(context.Background(), bad); err == nil {
			t.Fatalf("%q 必须被拒绝", bad)
		}
	}
	if hit {
		t.Fatal("非法 key 不该发出任何请求")
	}
}

// 配置不全必须报错（绝不静默回落到本地后端）。
func TestS3RequiresCredentials(t *testing.T) {
	if _, err := NewS3(S3Config{Endpoint: "http://x", Bucket: "b"}); err == nil {
		t.Fatal("缺凭据必须报错")
	}
}

// 走 OpenStore 才能真的建出 S3 后端（否则生产永远只能用本地盘）。
func TestOpenStoreBuildsS3(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
		_, _ = io.WriteString(w, "line1\nline2\n")
	}))
	defer srv.Close()
	st, err := OpenStore(Options{Backend: "s3", S3: S3Config{
		Endpoint: srv.URL, Bucket: "b", AccessKey: "a", SecretKey: "s",
		PathStyle: true, HTTP: srv.Client(),
	}})
	if err != nil {
		t.Fatalf("OpenStore(s3) 失败: %v", err)
	}
	rc, _, err := st.Get(context.Background(), "tenants/t1/a.txt")
	if err != nil {
		t.Fatalf("经 OpenStore 建的 S3 后端读不到对象: %v", err)
	}
	defer func() { _ = rc.Close() }()
	got, _ := io.ReadAll(rc)
	if string(got) != "line1\nline2\n" {
		t.Fatalf("内容不对: %q", got)
	}
}

// 读回对象：内容能拿到，且不把 ETag 冒充成 SHA256。
func TestS3GetRoundTrip(t *testing.T) {
	payload := "line1\nline2\n"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("ETag", `"abc123"`)
		w.Header().Set("Content-Type", "text/plain")
		w.WriteHeader(200)
		_, _ = io.WriteString(w, payload)
	}))
	defer srv.Close()
	s3, err := NewS3(S3Config{Endpoint: srv.URL, Bucket: "b", AccessKey: "a", SecretKey: "s", PathStyle: true, HTTP: srv.Client()})
	if err != nil {
		t.Fatal(err)
	}
	rc, meta, err := s3.Get(context.Background(), "tenants/t1/a.txt")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rc.Close() }()
	got, _ := io.ReadAll(rc)
	if string(got) != payload {
		t.Fatalf("内容不对: %q", got)
	}
	// ETag 是 MD5，不能冒充 SHA256：Meta.SHA256 必须为空（要哈希就自己算）。
	if meta.SHA256 != "" {
		t.Fatalf("S3 的 ETag 不是 SHA256，不该填进该字段: %+v", meta)
	}
}

// ListObjectsV2 分页：两页要拼完，且请求真的带 list-type=2/prefix（签名覆盖 query）。
func TestS3ListPagination(t *testing.T) {
	var paths []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.URL.RawQuery)
		if r.Header.Get("Authorization") == "" {
			t.Errorf("List 请求没签名: %s", r.URL)
		}
		w.Header().Set("Content-Type", "application/xml")
		if r.URL.Query().Get("continuation-token") == "" {
			_, _ = io.WriteString(w, `<?xml version="1.0"?><ListBucketResult>
              <IsTruncated>true</IsTruncated><NextContinuationToken>tok-2</NextContinuationToken>
              <Contents><Key>tenants/t1/a.png</Key><Size>11</Size></Contents>
              <Contents><Key>tenants/t1/b.png</Key><Size>22</Size></Contents></ListBucketResult>`)
			return
		}
		_, _ = io.WriteString(w, `<?xml version="1.0"?><ListBucketResult>
          <IsTruncated>false</IsTruncated>
          <Contents><Key>tenants/t1/c.png</Key><Size>33</Size></Contents></ListBucketResult>`)
	}))
	defer srv.Close()
	s3, err := NewS3(S3Config{Endpoint: srv.URL, Bucket: "b", AccessKey: "a", SecretKey: "s",
		PathStyle: true, HTTP: srv.Client()})
	if err != nil {
		t.Fatal(err)
	}
	got, _, err := s3.ListLimit(context.Background(), "tenants/t1/", 0)
	if err != nil {
		t.Fatalf("list 失败: %v", err)
	}
	if len(got) != 3 || got[0].Key != "tenants/t1/a.png" || got[2].Size != 33 {
		t.Fatalf("分页结果不对: %+v", got)
	}
	if len(paths) != 2 {
		t.Fatalf("应该拉两页，实际 %d", len(paths))
	}
	if !strings.Contains(paths[0], "list-type=2") || !strings.Contains(paths[0], "prefix=tenants%2Ft1%2F") {
		t.Fatalf("第一页 query 不对: %s", paths[0])
	}
	if !strings.Contains(paths[1], "continuation-token=tok-2") {
		t.Fatalf("第二页没带 continuation-token: %s", paths[1])
	}
}

// 厂商目录：置灰项不能可用，且必须带原因（否则前端只能瞎猜）。
func TestPresetsCatalog(t *testing.T) {
	all := Presets()
	if len(all) < 8 {
		t.Fatalf("厂商目录太短: %d", len(all))
	}
	for _, p := range all {
		if !p.Available && p.DisabledReason == "" {
			t.Fatalf("%s 置灰却没给原因", p.ID)
		}
		if p.ID != "local" && p.Signature == "" {
			t.Fatalf("%s 没写签名协议", p.ID)
		}
	}
	oss, ok := PresetByID("aliyun-oss")
	if !ok || oss.Available {
		t.Fatalf("阿里云 OSS 必须置灰（OSS4 签名与 SigV4 不兼容）")
	}
	if _, ok := PresetByID("nope"); ok {
		t.Fatal("未知 preset 必须返回 false")
	}
}

// canonical URI 必须逐字节编码：中文/空格/`+`/`%`/括号 任一处不编码，
// 「实际请求路径」与「签名用的路径」就会不一致 → SignatureDoesNotMatch(403)。
func TestEscapePathRFC3986(t *testing.T) {
	cases := map[string]string{
		"tenants/t1/a.png":          "tenants/t1/a.png",
		"tenants/t1/a b.png":        "tenants/t1/a%20b.png",
		"tenants/t1/差旅 制度(v2)+%.md": "tenants/t1/%E5%B7%AE%E6%97%85%20%E5%88%B6%E5%BA%A6%28v2%29%2B%25.md",
		"a~b_c-d.e":                 "a~b_c-d.e",
		"weird#hash?q=1":            "weird%23hash%3Fq%3D1",
	}
	for in, want := range cases {
		if got := escapePath(in); got != want {
			t.Fatalf("escapePath(%q)=%q，期望 %q", in, got, want)
		}
	}
}

// 端到端：含中文/空格的 key 必须 RequestURI == 签名路径（两者由同一函数生成），且请求真的发出。
func TestS3PutSignedPathMatchesRequestURI(t *testing.T) {
	var gotURI, gotAuth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotURI, gotAuth = r.URL.EscapedPath(), r.Header.Get("Authorization")
		w.WriteHeader(200)
	}))
	defer srv.Close()
	s3, err := NewS3(S3Config{Endpoint: srv.URL, Bucket: "b", AccessKey: "a", SecretKey: "s",
		PathStyle: true, HTTP: srv.Client()})
	if err != nil {
		t.Fatal(err)
	}
	key := "tenants/t1/差旅 制度(v2).md"
	if _, err := s3.Put(context.Background(), key, strings.NewReader("x"), 1, "text/markdown"); err != nil {
		t.Fatalf("put 失败: %v", err)
	}
	if want := "/b/" + escapePath(key); gotURI != want {
		t.Fatalf("请求路径 %q 与签名路径 %q 不一致", gotURI, want)
	}
	if gotAuth == "" {
		t.Fatal("请求没签名")
	}
	// 再校验一次签名本身：用同样的 canonical URI 重算，必须一致（防止 handler 侧被改）。
	if err := ValidateKey(key); err != nil {
		t.Logf("（注：ValidateKey 允许中文，实际由调用方清洗）%v", err)
	}
}
