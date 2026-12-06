package app

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"staffbot/services/control-plane/domain"
	"staffbot/services/control-plane/ports"
)

// fakeDocs 用固定正文模拟飞书，覆盖「正常 / 无权限 / 无凭证」三种结果。
type fakeDocs struct {
	content string
	err     error
}

func (f fakeDocs) Fetch(context.Context, string) (*ports.Doc, error) {
	if f.err != nil {
		return nil, f.err
	}
	return &ports.Doc{Token: "docx-token", Kind: "docx", Title: "差旅制度", Content: f.content}, nil
}

func TestParseLink(t *testing.T) {
	cases := []struct {
		in, kind, token string
		bad             bool
	}{
		{"https://xxx.feishu.cn/docx/AbCdEf123", "docx", "AbCdEf123", false},
		{"https://xxx.feishu.cn/wiki/Wk0987?from=share", "wiki", "Wk0987", false},
		{"https://xxx.larksuite.com/docx/Token99", "docx", "Token99", false},
		{"AbCdEf123", "docx", "AbCdEf123", false},
		{"https://xxx.feishu.cn/sheets/Sht1", "", "", true},
		{"", "", "", true},
	}
	for _, c := range cases {
		kind, token, err := domain.ParseFeishuLink(c.in)
		if c.bad {
			if err == nil {
				t.Fatalf("%q 应当解析失败，得到 %s/%s", c.in, kind, token)
			}
			continue
		}
		if err != nil || kind != c.kind || token != c.token {
			t.Fatalf("%q → %s/%s err=%v，期望 %s/%s", c.in, kind, token, err, c.kind, c.token)
		}
	}
}

func newKnowledgeSvc(t *testing.T, docs ports.DocFetcher) (*Service, domain.Principal) {
	t.Helper()
	store := newMemStore()
	t.Cleanup(func() {})
	svc := New(store, nil, nil, "00000000-0000-0000-0000-000000000001", nil)
	svc.Authz = &Authz{Store: store}
	m := &domain.Member{ID: "01930000-0000-7000-8000-000000000010", TenantID: svc.Tenant, Email: "a@b.c", DisplayName: "测试"}
	store.rolePerms[domain.RoleEnterpriseAdmin] = domain.AllPermissionKeys()
	if err := store.CreateMember(context.Background(), m, []string{domain.RoleEnterpriseAdmin}, "seed"); err != nil {
		t.Fatalf("create member: %v", err)
	}
	if docs != nil {
		svc.SetDocFetcher(docs)
	}
	return svc, domain.Principal{TenantID: svc.Tenant, MemberID: m.ID, Roles: []string{domain.RoleEnterpriseAdmin}}
}

// 未注入 DocFetcher 时必须 fail-closed，不能“假装成功”。
func TestCreateKnowledgeSourceFailClosed(t *testing.T) {
	svc, p := newKnowledgeSvc(t, nil)
	_, err := svc.CreateKnowledgeSource(context.Background(), p, "https://x.feishu.cn/docx/abc")
	var ae *AppError
	if !errors.As(err, &ae) || ae.Code != "SB-CP-1011" {
		t.Fatalf("期望 SB-CP-1011，得到 %v", err)
	}
}

// 飞书拒绝读取 → SB-CP-1013；正文为空 → SB-CP-1014 且源落 error 状态。
func TestCreateKnowledgeSourceErrors(t *testing.T) {
	svc, p := newKnowledgeSvc(t, fakeDocs{err: ports.ErrDocForbidden})
	_, err := svc.CreateKnowledgeSource(context.Background(), p, "https://x.feishu.cn/docx/abc")
	var ae *AppError
	if !errors.As(err, &ae) || ae.Code != "SB-CP-1013" {
		t.Fatalf("期望 SB-CP-1013，得到 %v", err)
	}

	svc2, p2 := newKnowledgeSvc(t, fakeDocs{content: "   "})
	if _, err := svc2.CreateKnowledgeSource(context.Background(), p2, "https://x.feishu.cn/docx/abc"); err == nil {
		t.Fatal("空正文应当失败")
	}
	src, _ := svc2.Store.KnowledgeSourceByTarget(context.Background(), p2.TenantID, "feishu", "abc")
	if src == nil || src.Status != "error" {
		t.Fatalf("失败也必须落 error 状态，得到 %#v", src)
	}
}

// 知识源有两个落点，缺一不可：
//  1. 同步时切片 + 向量入库（cp.knowledge_chunk）；
//  2. 保存 Agent 时**只**写检索元数据，正文不进 DSL（32k 配额与跨团队泄露同时消失）。
func TestKnowledgeSourceIndexesAndMarksRetrieval(t *testing.T) {
	svc, p := newKnowledgeSvc(t, fakeDocs{content: "## 住宿\n\n住宿标准：一线城市 550 元/晚。"})
	src, err := svc.CreateKnowledgeSource(context.Background(), p, "https://x.feishu.cn/docx/abc")
	if err != nil {
		t.Fatalf("create source: %v", err)
	}
	if src.Chunks == 0 {
		t.Fatal("同步成功必须建切片索引")
	}
	specRaw, _ := json.Marshal(map[string]any{
		"identity":  map[string]any{"display_name": "制度助手", "soul_md": "只依据资料回答。"},
		"model":     map[string]any{"route": "route:default-chat"},
		"knowledge": map[string]any{"source_ids": []string{src.ID}, "top_k": 5},
	})
	emp, err := svc.CreateEmployee(context.Background(), p, BasicInput{Spec: specRaw})
	if err != nil {
		t.Fatalf("create employee: %v", err)
	}
	specText := string(emp.DraftDSL)
	if strings.Contains(specText, "550 元/晚") {
		t.Fatalf("正文不得进 AgentSpec（改走运行时检索）: %s", specText)
	}
	if !strings.Contains(specText, `"source_ids"`) || !strings.Contains(specText, src.ID) {
		t.Fatalf("AgentSpec 必须只引用 source_ids: %s", specText)
	}
}

// 批量接入：非法链接逐条回显，不丢其它文档。
func TestCreateKnowledgeSourcesBatch(t *testing.T) {
	svc, p := newKnowledgeSvc(t, fakeDocs{content: "制度正文 550 元/晚。"})
	res, err := svc.CreateKnowledgeSources(context.Background(), p, []string{
		"https://x.feishu.cn/docx/aaa",
		"https://x.feishu.cn/sheets/nope",
		"https://x.feishu.cn/wiki/bbb",
	})
	if err != nil {
		t.Fatalf("batch: %v", err)
	}
	if len(res.Items) != 2 {
		t.Fatalf("成功条数 = %d，期望 2（%#v）", len(res.Items), res.Failed)
	}
	if len(res.Failed) != 1 || res.Failed[0].Code != "SB-CP-1012" {
		t.Fatalf("失败明细不对: %#v", res.Failed)
	}
	if res.Items[0].Chars == 0 || res.Items[0].Status != "ok" {
		t.Fatalf("快照未落: %#v", res.Items[0])
	}
}
