package app

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"

	"staffbot/kit/objstore"
	"staffbot/services/control-plane/domain"
)

// 下载：跨租户 key 一律 404（且不能返回任何内容）。
func TestDownloadFileCrossTenantReturns404(t *testing.T) {
	local, err := objstore.NewLocal(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	svc := New(nil, nil, nil, "t1", nil)
	svc.Objects = local
	ctx := context.Background()
	key := objstore.TenantKey("t2", "uploads", "u1", "secret.txt")
	if _, err := local.Put(ctx, key, strings.NewReader("S3CR3T"), 6, "text/plain"); err != nil {
		t.Fatal(err)
	}
	p := domain.Principal{TenantID: "t1", MemberID: "m1"}
	rc, _, err := svc.DownloadWorkspaceFile(ctx, p, key)
	if !errors.Is(err, ErrNotFound) {
		t.Fatalf("跨租户必须 404，得到 %v", err)
	}
	if rc != nil {
		t.Fatal("跨租户不得返回任何 reader")
	}
	// 非法 key（穿越）同样 404。
	if _, _, err := svc.DownloadWorkspaceFile(ctx, p, "tenants/t1/../../etc/passwd"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("非法 key 必须 404，得到 %v", err)
	}
	// 本租户正常可读。
	own := objstore.TenantKey("t1", "uploads", "u1", "ok.txt")
	if _, err := local.Put(ctx, own, strings.NewReader("ok"), 2, "text/plain"); err != nil {
		t.Fatal(err)
	}
	rc, meta, err := svc.DownloadWorkspaceFile(ctx, p, own)
	if err != nil || meta.Size != 2 {
		t.Fatalf("本租户应可读: %v meta=%+v", err, meta)
	}
	body, _ := io.ReadAll(rc)
	_ = rc.Close()
	if string(body) != "ok" {
		t.Fatalf("内容不对: %q", body)
	}
}

// 聊天附件是全员能力：普通成员（无 employee_create）也必须能上传，
// 否则「谁能建 Agent」会被误当成「谁能发文件」。
func TestMemberWithoutCreatePermCanUploadWorkspaceFile(t *testing.T) {
	local, err := objstore.NewLocal(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	ms := newMemStore()
	svc := New(ms, nil, nil, "t1", nil)
	svc.Objects = local
	ctx := context.Background()
	p := domain.Principal{TenantID: "t1", MemberID: "m1", Roles: []string{domain.RoleMember}}

	ref, err := svc.UploadWorkspaceFile(ctx, p, "../../报表 汇总.xlsx", strings.NewReader("hello"), "text/plain")
	if err != nil {
		t.Fatalf("普通成员应可上传，得到 %v", err)
	}
	if !objstore.BelongsToTenant(ref.ObjectKey, "t1") {
		t.Fatalf("key 必须带本租户前缀: %s", ref.ObjectKey)
	}
	if strings.Contains(ref.Filename, "..") || strings.Contains(ref.Filename, "/") {
		t.Fatalf("文件名必须清洗到 basename: %q", ref.Filename)
	}
	// 读回来一致（顺带证明租户前缀可读）。
	rc, meta, err := svc.DownloadWorkspaceFile(ctx, p, ref.ObjectKey)
	if err != nil {
		t.Fatalf("自己上传的应可读: %v", err)
	}
	body, _ := io.ReadAll(rc)
	_ = rc.Close()
	if string(body) != "hello" || meta.Size != 5 {
		t.Fatalf("内容/大小不对: %q %d", body, meta.Size)
	}
	// 审计仍在（上传是可审计动作），但不记正文。
	ms.mu.Lock()
	defer ms.mu.Unlock()
	found := false
	for _, a := range ms.audits {
		if a.Action == "workspace.file.upload" {
			found = true
			if strings.Contains(string(a.Detail), "hello") {
				t.Fatalf("审计不得含正文: %s", a.Detail)
			}
		}
	}
	if !found {
		t.Fatal("上传必须落 workspace.file.upload 审计")
	}
}

// 表单不合法必须是 409：返回 200 会让 UI 以为提交成功，静默轮询一个永远不动的 paused run。
func TestResumeFormInvalidReturns409(t *testing.T) {
	rt := &fakeRT{resumeResult: "INVALID_FORM", resumeToast: "表单校验未通过：「环境」为必填"}
	svc := New(newMemStore(), rt, nil, "t1", nil)
	p := domain.Principal{TenantID: "t1", MemberID: "m1", Roles: []string{domain.RoleMember}}
	_, _, err := svc.ResumeRun(context.Background(), p, "run-1", "task-1", `{}`)
	ae, ok := err.(*AppError)
	if !ok {
		t.Fatalf("必须是 AppError 才能映射 HTTP 状态，得到 %T %v", err, err)
	}
	if ae.Status != 409 || ae.Code != "SB-RUN-4051" {
		t.Fatalf("表单不合法必须 409 SB-RUN-4051，得到 %d %s", ae.Status, ae.Code)
	}
}

// 纠偏的三种结果必须区分成 404/409/429：合并成一个错误会让 IM/控制台给出错误文案。
func TestSteerRunMapsResults(t *testing.T) {
	cases := []struct {
		status string
		want   int
		code   string
	}{
		{"NOT_RUNNING", 409, "SB-RUN-1010"},
		{"QUEUE_FULL", 429, "SB-RUN-1011"},
		{"NOT_FOUND", 404, "SB-RUN-1009"},
	}
	for _, tc := range cases {
		rt := &fakeRT{steerStatus: tc.status}
		svc := New(newMemStore(), rt, nil, "t1", nil)
		p := domain.Principal{TenantID: "t1", MemberID: "m1", Roles: []string{domain.RoleMember}}
		_, err := svc.SteerRun(context.Background(), p, "run-1", "补充一句")
		ae, ok := err.(*AppError)
		if !ok || ae.Status != tc.want || ae.Code != tc.code {
			t.Fatalf("%s → 期望 %d/%s，得到 %v", tc.status, tc.want, tc.code, err)
		}
	}
	// QUEUED → 200 且带队列深度。
	rt := &fakeRT{steerStatus: "QUEUED", steerDepth: 3}
	svc := New(newMemStore(), rt, nil, "t1", nil)
	out, err := svc.SteerRun(context.Background(), domain.Principal{TenantID: "t1", MemberID: "m1"}, "run-1", "补充")
	if err != nil || !out.Accepted || out.QueueDepth != 3 {
		t.Fatalf("QUEUED 应 200 accepted/depth=3: %+v %v", out, err)
	}
}
