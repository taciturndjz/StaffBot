package app

import (
	"bytes"
	"context"
	"image"
	"image/color"
	"image/png"
	"io"
	"strings"
	"testing"

	"staffbot/kit/objstore"
	"staffbot/services/control-plane/domain"
)

func pngBytes(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	img.Set(0, 0, color.RGBA{R: 120, G: 90, B: 200, A: 255})
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// 公开读的白名单是本功能的唯一安全边界：只允许 tenants/*/avatars/*，
// 附件（uploads）、工作区产物、以及少一段/多一段的 key 全部拒绝。
func TestIsAvatarKeyWhitelist(t *testing.T) {
	ok := "tenants/t1/avatars/0192f0-abc.png"
	if !IsAvatarKey(ok) {
		t.Fatalf("合法头像 key 被拒: %s", ok)
	}
	for _, bad := range []string{
		"tenants/t1/uploads/x.png",      // 聊天附件：绝不能公开读
		"tenants/t1/avatars/",           // 少一段
		"tenants/t1/avatars/a/b.png",    // 多一段（子目录）
		"tenants//avatars/x.png",        // 空租户
		"avatars/x.png",                 // 缺租户前缀
		"tenants/t1/avatars/../x.png",   // 穿越
		"tenants/t1/avatarsx/x.png",     // 前缀相近的另一类
		"tenants/t1/avatars/x.png.meta", // 元信息文件也不是图片
	} {
		if IsAvatarKey(bad) {
			t.Fatalf("非法 key 被放行: %s", bad)
		}
	}
}

func TestUploadAndOpenAvatar(t *testing.T) {
	objs, err := objstore.NewLocal(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	svc := New(newMemStore(), nil, nil, "t1", nil)
	svc.Objects = objs
	p := domain.Principal{TenantID: "t1", MemberID: "m1"}
	ctx := context.Background()

	raw := pngBytes(t, 32, 32)
	meta, err := svc.UploadAvatar(ctx, p, bytes.NewReader(raw))
	if err != nil {
		t.Fatalf("上传失败: %v", err)
	}
	if !IsAvatarKey(meta.Key) || !strings.HasSuffix(meta.Key, ".png") {
		t.Fatalf("key 不合法: %s", meta.Key)
	}
	rc, got, err := svc.OpenAvatar(ctx, meta.Key)
	if err != nil {
		t.Fatalf("读取失败: %v", err)
	}
	defer rc.Close()
	body, _ := io.ReadAll(rc)
	if !bytes.Equal(body, raw) || got.Size != int64(len(raw)) || got.ContentType != "image/png" {
		t.Fatalf("读回的字节/元信息不一致: size=%d ct=%s", got.Size, got.ContentType)
	}

	// 附件 key 即使真实存在也不能从公开入口读到（OpenAvatar 先白名单后 Get）。
	attachKey := objstore.TenantKey("t1", "uploads", "", "secret.txt")
	if _, err := objs.Put(ctx, attachKey, strings.NewReader("机密"), -1, "text/plain"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := svc.OpenAvatar(ctx, attachKey); err == nil {
		t.Fatal("附件被公开读了")
	}
}

func TestUploadAvatarRejects(t *testing.T) {
	objs, _ := objstore.NewLocal(t.TempDir())
	svc := New(newMemStore(), nil, nil, "t1", nil)
	svc.Objects = objs
	p := domain.Principal{TenantID: "t1", MemberID: "m1"}
	ctx := context.Background()

	big := make([]byte, MaxAvatarBytes+1)
	if _, err := svc.UploadAvatar(ctx, p, bytes.NewReader(big)); err == nil {
		t.Fatal("超大文件被接受")
	}
	if _, err := svc.UploadAvatar(ctx, p, strings.NewReader("<svg onload=alert(1)/>")); err == nil {
		t.Fatal("非图片被接受")
	}
	huge := pngBytes(t, 16, 2000)
	if _, err := svc.UploadAvatar(ctx, p, bytes.NewReader(huge)); err == nil {
		t.Fatal("超长边被接受")
	}
	// 没有对象存储时必须明确 503，不能静默成功。
	svc.Objects = nil
	if _, err := svc.UploadAvatar(ctx, p, bytes.NewReader(pngBytes(t, 8, 8))); err == nil {
		t.Fatal("未配置对象存储仍返回成功")
	}
}
