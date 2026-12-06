package objstore

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// 拨号器必须在**连接时**拦住元数据地址：只在校验时解析一次是挡不住 DNS 重绑定的。
func TestSafeDialContextBlocksMetadataIPs(t *testing.T) {
	for _, addr := range []string{
		"169.254.169.254:80",
		"100.100.100.200:80",
		"[fd00:ec2::254]:80",
		"0.0.0.0:80",
	} {
		if _, err := SafeDialContext(context.Background(), "tcp", addr); err == nil {
			t.Fatalf("%s 必须被拒绝", addr)
		}
	}
	// 正常域名/私网地址不该被地址规则挡掉（这里只断言「不是被规则拒」）。
	_, err := SafeDialContext(context.Background(), "tcp", "127.0.0.1:1")
	if err == nil {
		t.Fatal("127.0.0.1:1 应该连接失败（端口没监听），不该成功")
	}
	if strings.Contains(err.Error(), "已拒绝") {
		t.Fatalf("回环地址不该命中黑名单: %v", err)
	}
}

func TestBlockedIPRules(t *testing.T) {
	ok := []string{"10.1.2.3", "172.16.0.9", "192.168.1.10", "127.0.0.1"}
	for _, s := range ok {
		if BlockedIP(net.ParseIP(s)) {
			t.Fatalf("私网/回环不该被拦: %s", s)
		}
	}
	bad := []string{"169.254.1.1", "100.100.100.200", "fd00:ec2::254", "0.0.0.0", "fe80::1"}
	for _, s := range bad {
		if !BlockedIP(net.ParseIP(s)) {
			t.Fatalf("必须被拦: %s", s)
		}
	}
}

// ListLimit 截断标志：够 limit 就要说 truncated（UI 显示 1000+），且最多返回 limit 条。
func TestLocalListLimitTruncates(t *testing.T) {
	l, err := NewLocal(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	for _, k := range []string{"tenants/t1/a", "tenants/t1/b", "tenants/t1/c", "tenants/t2/d"} {
		if _, err := l.Put(ctx, k, strings.NewReader("x"), 1, "text/plain"); err != nil {
			t.Fatal(err)
		}
	}
	got, truncated, err := l.ListLimit(ctx, "tenants/t1/", 2)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || !truncated {
		t.Fatalf("截断语义不对: n=%d truncated=%v", len(got), truncated)
	}
	got, truncated, err = l.ListLimit(ctx, "tenants/t1/", 3)
	if err != nil || len(got) != 3 || truncated {
		t.Fatalf("恰好等于 limit 时不该标截断: n=%d truncated=%v err=%v", len(got), truncated, err)
	}
	// 前缀目录不存在 = 空结果，不是错误
	got, truncated, err = l.ListLimit(ctx, "tenants/nope/", 10)
	if err != nil || len(got) != 0 || truncated {
		t.Fatalf("不存在的目录应返回空: n=%d err=%v", len(got), err)
	}
}

// BUG 回归：首页刚好填满 limit 且 IsTruncated=true 时，
// 不能进下一轮算出 max-keys=0（S3 会 400）。必须直接收口 truncated=true。
func TestS3ListLimitExactPageFull(t *testing.T) {
	var queries []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		queries = append(queries, r.URL.RawQuery)
		w.Header().Set("Content-Type", "application/xml")
		_, _ = io.WriteString(w, `<?xml version="1.0"?><ListBucketResult>
          <IsTruncated>true</IsTruncated><NextContinuationToken>tok-2</NextContinuationToken>
          <Contents><Key>tenants/t1/a</Key><Size>1</Size></Contents>
          <Contents><Key>tenants/t1/b</Key><Size>1</Size></Contents></ListBucketResult>`)
	}))
	defer srv.Close()
	s3, err := NewS3(S3Config{Endpoint: srv.URL, Bucket: "b", AccessKey: "a", SecretKey: "s",
		PathStyle: true, HTTP: srv.Client()})
	if err != nil {
		t.Fatal(err)
	}
	got, truncated, err := s3.ListLimit(context.Background(), "tenants/t1/", 2)
	if err != nil {
		t.Fatalf("list 失败: %v", err)
	}
	if len(got) != 2 || !truncated {
		t.Fatalf("刚好填满时应收口为 truncated: n=%d truncated=%v", len(got), truncated)
	}
	if len(queries) != 1 {
		t.Fatalf("不该发起第二轮（会算出 max-keys=0）: %v", queries)
	}
}

// BUG 回归：前缀是「半截名字」（不是完整目录）时必须仍能命中，
// 返回空等于迁移漏对象。
func TestLocalListPartialPrefix(t *testing.T) {
	l, err := NewLocal(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	for _, k := range []string{"tenants/t1/avatars/a.png", "tenants/t1/uploads/b.txt"} {
		if _, err := l.Put(ctx, k, strings.NewReader("x"), 1, "text/plain"); err != nil {
			t.Fatal(err)
		}
	}
	got, _, err := l.ListLimit(ctx, "tenants/t1/avat", 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].Key != "tenants/t1/avatars/a.png" {
		t.Fatalf("半截前缀必须能命中: %+v", got)
	}
}

// 控制字符必须在 ValidateKey 就被拒（以前是 URL 构造失败兜底，改逐字节转义后没了）。
// 这条同时锁住「escapePath 变严不能顺手放宽 key 校验」。
func TestValidateKeyRejectsControlBytes(t *testing.T) {
	for _, bad := range []string{"a\x00b", "a\nb", "a\rb", "a\bb", "a\x7fb", "a\b"} {
		if err := ValidateKey(bad); err == nil {
			t.Fatalf("%q 必须被 ValidateKey 拒绝", bad)
		}
	}
	if err := ValidateKey("tenants/t1/差旅 制度(v2).md"); err != nil {
		t.Fatalf("中文与空格是合法 key（由调用方清洗），不该在这里拒: %v", err)
	}
}
