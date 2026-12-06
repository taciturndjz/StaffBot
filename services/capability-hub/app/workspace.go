package app

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"path"
	"sort"
	"strings"
	"time"

	"staffbot/kit/objstore"
	"staffbot/services/capability-hub/domain"
	"staffbot/services/capability-hub/ports"
)

// WorkspaceFile 是对象存储里的一个文件引用（不含正文）。
type WorkspaceFile struct {
	ObjectKey   string
	Filename    string
	ContentType string
	Size        int64
	SHA256      string
}

// SyncInputs 把附件从对象存储搬进沙箱 /workspace/inputs/。
//
// 安全要点：
//   - 每个 key 必须属于本租户（否则就是跨租户偷读）；
//   - 文件名只留 basename（防 ../ 拼出工作区外的路径）；
//   - 单文件 20MB 硬上限（io.LimitReader），单次最多 5 个；
//   - 打开失败/超大只跳过该文件并如实回传原因（不静默）。
func (s *Service) SyncInputs(ctx context.Context, tenantID, workspaceID string, files []WorkspaceFile) (paths, skipped []string, total int64, err error) {
	if s.Objects == nil || s.Box == nil {
		return nil, nil, 0, domain.Business("工作区同步未启用（缺少对象存储或沙箱）")
	}
	if tenantID == "" || workspaceID == "" {
		return nil, nil, 0, domain.Business("缺少 tenant_id / workspace_id")
	}
	ref := ports.WorkspaceRef{TenantID: tenantID, WorkspaceID: workspaceID}
	if _, err := s.Box.Ensure(ctx, ref); err != nil {
		return nil, nil, 0, err
	}
	// 先清空 inputs 目录：同名残留会让模型读到上一次的文件（真实脏数据来源）。
	if res, err := s.Box.Exec(ctx, ref, ports.ExecRequest{Argv: []string{"sh", "-c", "rm -rf /workspace/inputs && mkdir -p /workspace/inputs"}}); err != nil || res.ExitCode != 0 {
		return nil, nil, 0, fmt.Errorf("准备 inputs 目录失败: %v", err)
	}

	used := map[string]bool{}
	for _, f := range files {
		if len(paths) >= domain.MaxInputFiles {
			skipped = append(skipped, fmt.Sprintf("%s: 超过单次 %d 个附件上限", f.Filename, domain.MaxInputFiles))
			continue
		}
		if !objstore.BelongsToTenant(f.ObjectKey, tenantID) {
			// 不泄露「这个 key 存在但属于别人」：直接按非法拒绝。
			skipped = append(skipped, f.Filename+": 附件不属于当前租户")
			continue
		}
		if err := objstore.ValidateKey(f.ObjectKey); err != nil {
			skipped = append(skipped, f.Filename+": 非法的对象 key")
			continue
		}
		name, err := domain.SanitizeFilename(pick(f.Filename, path.Base(f.ObjectKey)))
		if err != nil {
			skipped = append(skipped, f.Filename+": 文件名不合法")
			continue
		}
		name = domain.UniqueName(name, used)

		rc, meta, err := s.Objects.Get(ctx, f.ObjectKey)
		if err != nil {
			skipped = append(skipped, name+": 附件读取失败")
			continue
		}
		if meta.Size > domain.MaxAttachmentBytes {
			_ = rc.Close()
			skipped = append(skipped, fmt.Sprintf("%s: 超过 %dMB 上限", name, domain.MaxAttachmentBytes>>20))
			continue
		}
		// 上限在读取时再兜一次：meta.Size 可能是旧的/伪造的。
		data, rerr := io.ReadAll(io.LimitReader(rc, domain.MaxAttachmentBytes+1))
		_ = rc.Close()
		if rerr != nil {
			skipped = append(skipped, name+": 附件读取中断")
			continue
		}
		if len(data) > domain.MaxAttachmentBytes {
			skipped = append(skipped, fmt.Sprintf("%s: 超过 %dMB 上限", name, domain.MaxAttachmentBytes>>20))
			continue
		}
		rel := "inputs/" + name
		if err := s.Box.WriteFile(ctx, ref, rel, data); err != nil {
			skipped = append(skipped, name+": 写入工作区失败")
			continue
		}
		paths = append(paths, "/workspace/"+rel)
		total += int64(len(data))
	}
	if len(paths) == 0 && len(skipped) > 0 {
		return nil, skipped, 0, domain.Business("所有附件都未能写入工作区")
	}
	return paths, skipped, total, nil
}

// CollectOutputs 扫描 /workspace/outputs/ 并上传到对象存储，返回可下载引用。
//
// 安全要点（这里是唯一能把沙箱内容送出边界的地方）：
//   - `-type f` 排除目录与符号链接（★★★★★：`ln -s /etc/passwd outputs/x` 必须带不出去）；
//   - 每个文件 realpath 必须在 /workspace/outputs/ 内（双层保险）；
//   - 单文件 20MB、最多 10 个；
//   - 只读 2 层（惰性扫描，避免深目录把容器 io 打满）。
func (s *Service) CollectOutputs(ctx context.Context, tenantID, workspaceID, runID string) (out []WorkspaceFile, skipped []string, err error) {
	if s.Objects == nil || s.Box == nil {
		return nil, nil, domain.Business("产物回收未启用（缺少对象存储或沙箱）")
	}
	if tenantID == "" || workspaceID == "" {
		return nil, nil, domain.Business("缺少 tenant_id / workspace_id")
	}
	ref := ports.WorkspaceRef{TenantID: tenantID, WorkspaceID: workspaceID}
	// 没有容器就没有产物：返回空而不是报错（多数 run 不碰沙箱）。
	if _, err := s.Box.Exec(ctx, ref, ports.ExecRequest{
		Argv: []string{"sh", "-c", "test -d /workspace/outputs && echo ok || echo none"},
	}); err != nil {
		return nil, nil, err
	}
	res, err := s.Box.Exec(ctx, ref, ports.ExecRequest{
		Argv:    []string{"find", "/workspace/outputs", "-maxdepth", "2", "-type", "f", "-printf", "%s %p\n"},
		Timeout: 15 * time.Second,
	})
	if err != nil {
		return nil, nil, err
	}
	if res.ExitCode != 0 {
		// outputs 目录不存在（find 报错）不是故障：没有产物而已。
		return nil, nil, nil
	}
	lines := strings.Split(strings.TrimSpace(string(res.Stdout)), "\n")
	sort.Strings(lines)
	for _, line := range lines {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		if len(out) >= domain.MaxOutputFiles {
			skipped = append(skipped, fmt.Sprintf("超过单次 %d 个产物上限，其余未回收", domain.MaxOutputFiles))
			break
		}
		var size int64
		var abs string
		if _, err := fmt.Sscanf(line, "%d %s", &size, &abs); err != nil || abs == "" {
			continue
		}
		if !strings.HasPrefix(abs, "/workspace/outputs/") {
			skipped = append(skipped, path.Base(abs)+": 不在 outputs 目录内")
			continue
		}
		if size > domain.MaxAttachmentBytes {
			skipped = append(skipped, path.Base(abs)+": 超过 20MB 上限")
			continue
		}
		// realpath 双保险：拦掉「find 看到的是普通文件，但路径上有符号链接目录」的情况。
		real, rerr := s.Box.ResolvePath(ctx, ref, strings.TrimPrefix(abs, "/workspace/"))
		if rerr != nil || !strings.HasPrefix(real, "/workspace/outputs/") {
			skipped = append(skipped, path.Base(abs)+": 路径越界或无法解析")
			continue
		}
		data, derr := s.Box.ReadFile(ctx, ref, strings.TrimPrefix(real, "/workspace/"))
		if derr != nil {
			skipped = append(skipped, path.Base(abs)+": 读取失败")
			continue
		}
		if len(data) > domain.MaxAttachmentBytes {
			skipped = append(skipped, path.Base(abs)+": 超过 20MB 上限")
			continue
		}
		name, serr := domain.SanitizeFilename(path.Base(real))
		if serr != nil {
			skipped = append(skipped, path.Base(real)+": 文件名不合法")
			continue
		}
		key := objstore.TenantKey(tenantID, "artifacts", runID, name)
		meta, perr := s.Objects.Put(ctx, key, strings.NewReader(string(data)), int64(len(data)), contentTypeOf(name))
		if perr != nil {
			skipped = append(skipped, name+": 上传产物失败")
			continue
		}
		sum := sha256.Sum256(data)
		out = append(out, WorkspaceFile{
			ObjectKey: meta.Key, Filename: name, ContentType: meta.ContentType,
			Size: int64(len(data)), SHA256: hex.EncodeToString(sum[:]),
		})
	}
	return out, skipped, nil
}

// contentTypeOf 是极简推断：只区分几类常见产物，其余按二进制流。
// 下载接口一律带 Content-Disposition: attachment + nosniff，不靠 content-type 做安全。
func contentTypeOf(name string) string {
	switch strings.ToLower(path.Ext(name)) {
	case ".txt", ".md", ".csv", ".log", ".json", ".yaml", ".yml":
		return "text/plain; charset=utf-8"
	case ".html", ".htm":
		return "text/html; charset=utf-8"
	case ".png":
		return "image/png"
	case ".jpg", ".jpeg":
		return "image/jpeg"
	case ".pdf":
		return "application/pdf"
	}
	return "application/octet-stream"
}
