// Package docker 是沙箱的 Docker Engine 适配器（手写 Engine API，不引 docker SDK）。
//
// 为什么手写：docker/docker 客户端会拉进整棵 docker 依赖树（containerd/openshift 等），
// 而我们只需要 6 个端点（create/start/stop/remove/exec/archive）。
//
// 安全边界在这里硬编码，不做成配置项（可配就会被配松）：
//
//	--read-only 根文件系统、--network=none、--cap-drop=ALL、no-new-privileges、
//	memory/cpu/pids 限额，只有 /workspace（命名卷）与 /tmp（tmpfs）可写。
package docker

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"staffbot/services/capability-hub/domain"
	"staffbot/services/capability-hub/ports"
)

const apiVersion = "v1.44"

// maxReadBytes 是单次 fs.read/fs.edit 读取的上限（4MB）。
// 为什么不是「按行窗口只读自己需要的部分」：tar 归档接口没有 range 语义，
// 要么全读要么不读；真要按需读就得进容器跑 sed —— 那是 shell.exec 的职责。
const maxReadBytes = 4 << 20

// Options 是适配器的运行时参数（连接方式与镜像名）。
type Options struct {
	// Host 是 Engine 地址：unix:///var/run/docker.sock（默认）或 tcp://127.0.0.1:2375。
	Host  string
	Image string
	// ContainerPrefix 让多环境共用一个 Docker 时不互相踩（默认 sb-cap）。
	ContainerPrefix string
}

// Client 实现 ports.Sandbox。
type Client struct {
	opts     Options
	http     *http.Client
	baseURL  string
	sessions ports.Store
}

// New 建立适配器；sessions 用于创建前查已有容器（避免重复创建）。
func New(opts Options, sessions ports.Store) *Client {
	c := &Client{opts: opts, sessions: sessions}
	c.baseURL = "http://docker"
	if strings.HasPrefix(opts.Host, "tcp://") {
		c.baseURL = "http://" + strings.TrimPrefix(opts.Host, "tcp://")
		c.http = &http.Client{Timeout: 60 * time.Second}
		return c
	}
	socket := strings.TrimPrefix(opts.Host, "unix://")
	if socket == "" || socket == opts.Host {
		socket = "/var/run/docker.sock"
	}
	tr := &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "unix", socket)
		},
	}
	c.http = &http.Client{Transport: tr, Timeout: 120 * time.Second}
	return c
}

func (c *Client) containerName(ref ports.WorkspaceRef) string {
	return c.opts.ContainerPrefix + "-" + shortHash(ref.TenantID+"|"+ref.WorkspaceID)
}

func (c *Client) volumeName(ref ports.WorkspaceRef) string {
	return c.opts.ContainerPrefix + "-ws-" + shortHash(ref.TenantID+"|"+ref.WorkspaceID)
}

// Ensure 保证容器 ready：已有且 running 直接返回；stopped 则 start；不存在则创建。
// 返回容器 id：调用方要把它写进 cap.workspace_session（否则 Reaper 永远扫不到）。
func (c *Client) Ensure(ctx context.Context, ref ports.WorkspaceRef) (string, error) {
	status, id, err := c.inspect(ctx, c.containerName(ref))
	if err != nil {
		return "", err
	}
	switch status {
	case "running":
		return id, nil
	case "exited", "created", "paused":
		return id, c.do(ctx, http.MethodPost, "/containers/"+id+"/start", nil, nil)
	case "missing":
		return c.create(ctx, ref)
	default:
		// dead / removing：清掉重来（不清就会一直失败）。
		_ = c.do(ctx, http.MethodDelete, "/containers/"+id+"?force=1", nil, nil)
		return c.create(ctx, ref)
	}
}

// create 创建并启动沙箱容器。隔离参数全部硬编码。
func (c *Client) create(ctx context.Context, ref ports.WorkspaceRef) (string, error) {
	mem := int64(512 * 1024 * 1024)
	pids := int64(128)
	body := map[string]any{
		"Image":      c.opts.Image,
		"Cmd":        []string{"sleep", "infinity"},
		"WorkingDir": "/workspace",
		"User":       "1000:1000",
		"HostConfig": map[string]any{
			"ReadonlyRootfs": true,
			"NetworkMode":    "none",
			"Memory":         mem,
			"NanoCpus":       int64(1_000_000_000),
			"PidsLimit":      &pids,
			"CapDrop":        []string{"ALL"},
			"SecurityOpt":    []string{"no-new-privileges"},
			// 只有这两处可写：命名卷（跨重启保活）与 tmpfs（临时文件）。
			"Binds": []string{c.volumeName(ref) + ":/workspace"},
			"Tmpfs": map[string]string{"/tmp": "rw,noexec,nosuid,size=64m"},
		},
	}
	var out struct {
		ID string `json:"Id"`
	}
	name := url.QueryEscape(c.containerName(ref))
	if err := c.do(ctx, http.MethodPost, "/containers/create?name="+name, body, &out); err != nil {
		return "", fmt.Errorf("create sandbox: %w", err)
	}
	if out.ID == "" {
		return "", errors.New("create sandbox: empty container id")
	}
	if err := c.do(ctx, http.MethodPost, "/containers/"+out.ID+"/start", nil, nil); err != nil {
		return out.ID, fmt.Errorf("start sandbox: %w", err)
	}
	return out.ID, nil
}

// inspect 返回容器的粗粒度状态；不存在返回 "missing"（不当作错误）。
func (c *Client) inspect(ctx context.Context, name string) (status, id string, err error) {
	var out struct {
		ID    string `json:"Id"`
		State struct {
			Status string `json:"Status"`
		} `json:"State"`
	}
	err = c.do(ctx, http.MethodGet, "/containers/"+url.PathEscape(name)+"/json", nil, &out)
	if err != nil {
		var se *statusError
		if errors.As(err, &se) && se.Code == http.StatusNotFound {
			return "missing", "", nil
		}
		return "", "", err
	}
	return out.State.Status, out.ID, nil
}

// Exec 创建 exec 实例并启动，解析多路复用流（stdout=1 / stderr=2）。
func (c *Client) Exec(ctx context.Context, ref ports.WorkspaceRef, req ports.ExecRequest) (ports.ExecResult, error) {
	if _, err := c.Ensure(ctx, ref); err != nil {
		return ports.ExecResult{}, err
	}
	_, id, err := c.inspect(ctx, c.containerName(ref))
	if err != nil {
		return ports.ExecResult{}, err
	}
	workDir := req.WorkDir
	if workDir == "" {
		workDir = "/workspace"
	}
	timeout := req.Timeout
	if timeout <= 0 {
		timeout = 30 * time.Second
	}
	argv := req.Argv
	// 用容器内的 `timeout` 强杀进程组：Go 侧 ctx 超时只能断开连接，杀不掉孙进程。
	secs := fmt.Sprintf("%.1f", timeout.Seconds())
	argv = append([]string{"timeout", "-s", "KILL", secs}, argv...)

	execID, err := c.execCreate(ctx, id, argv, workDir)
	if err != nil {
		return ports.ExecResult{}, err
	}
	// 多留 2s 给容器内 timeout 收尾，避免 Go 先超时导致拿不到 exit code。
	cctx, cancel := context.WithTimeout(ctx, timeout+2*time.Second)
	defer cancel()
	res, err := c.execStart(cctx, execID)
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) || errors.Is(cctx.Err(), context.DeadlineExceeded) {
			return ports.ExecResult{ExitCode: -1, TimedOut: true, Stderr: []byte("命令执行超时（已强制终止）")}, nil
		}
		return ports.ExecResult{}, err
	}
	if res.ExitCode == 137 {
		res.TimedOut = true
	}
	return res, nil
}

// decodeExecStream 解析 Docker exec 的多路复用流（8 字节头：type(1)+保留(3)+大端长度(4)）。
//
// 必须带 carry 缓冲：帧会跨 read 边界（32KB 缓冲 vs 大段输出是常态），
// 旧实现每轮从 buf 重新切帧，跨界帧被直接丢弃 —— shell.exec 的输出会**静默变短**。
func decodeExecStream(r io.Reader, stdout, stderr io.Writer) error {
	const headerLen = 8
	carry := make([]byte, 0, 64*1024)
	buf := make([]byte, 32*1024)
	for {
		n, err := r.Read(buf)
		if n > 0 {
			carry = append(carry, buf[:n]...)
			for len(carry) >= headerLen {
				size := int(carry[4])<<24 | int(carry[5])<<16 | int(carry[6])<<8 | int(carry[7])
				if size < 0 {
					return errors.New("exec stream: 非法帧长度")
				}
				if len(carry) < headerLen+size {
					break // 载荷还没到齐，留着下一轮接着拼
				}
				payload := carry[headerLen : headerLen+size]
				if carry[0] == 2 {
					if _, werr := stderr.Write(payload); werr != nil {
						return werr
					}
				} else if _, werr := stdout.Write(payload); werr != nil {
					return werr
				}
				// 用拷贝而不是切片前移：避免 carry 无限增长（大输出时反复 append）。
				carry = append(carry[:0], carry[headerLen+size:]...)
			}
		}
		if err != nil {
			if errors.Is(err, io.EOF) {
				if len(carry) > 0 {
					// 流结束仍有残帧：说明上游被截断，如实报错而不是假装成功。
					return fmt.Errorf("exec stream: 尾部残留 %d 字节未成帧", len(carry))
				}
				return nil
			}
			return err
		}
	}
}

func (c *Client) execCreate(ctx context.Context, containerID string, argv []string, workDir string) (string, error) {
	body := map[string]any{
		"Cmd": argv, "AttachStdout": true, "AttachStderr": true, "WorkingDir": workDir,
	}
	var out struct {
		ID string `json:"Id"`
	}
	if err := c.do(ctx, http.MethodPost, "/containers/"+containerID+"/exec", body, &out); err != nil {
		return "", fmt.Errorf("exec create: %w", err)
	}
	return out.ID, nil
}

func (c *Client) execStart(ctx context.Context, execID string) (ports.ExecResult, error) {
	body, err := json.Marshal(map[string]any{"Detach": false, "Tty": false})
	if err != nil {
		return ports.ExecResult{}, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost,
		c.baseURL+"/"+apiVersion+"/exec/"+execID+"/start", bytes.NewReader(body))
	if err != nil {
		return ports.ExecResult{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.http.Do(req)
	if err != nil {
		return ports.ExecResult{}, wrapUnavailable(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		return ports.ExecResult{}, readStatusError(resp)
	}
	var stdout, stderr bytes.Buffer
	if err := decodeExecStream(resp.Body, &stdout, &stderr); err != nil {
		return ports.ExecResult{}, err
	}
	code := 0
	cctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var info struct {
		ExitCode int `json:"ExitCode"`
	}
	if err := c.do(cctx, http.MethodGet, "/exec/"+execID+"/json", nil, &info); err == nil {
		code = info.ExitCode
	}
	return ports.ExecResult{Stdout: stdout.Bytes(), Stderr: stderr.Bytes(), ExitCode: code}, nil
}

// ReadFile 用 archive（tar）读，避免为「读文件」再进一次 shell。
func (c *Client) ReadFile(ctx context.Context, ref ports.WorkspaceRef, rel string) ([]byte, error) {
	_, id, err := c.inspect(ctx, c.containerName(ref))
	if err != nil {
		return nil, err
	}
	if id == "" {
		return nil, fmt.Errorf("%w: 沙箱不存在", domain.ErrNotFound)
	}
	resp, err := c.raw(ctx, http.MethodGet,
		"/containers/"+id+"/archive?path="+url.QueryEscape("/workspace/"+rel), nil)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	tr := tar.NewReader(resp.Body)
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return nil, fmt.Errorf("%w: %s", domain.ErrNotFound, rel)
		}
		if err != nil {
			return nil, wrapUnavailable(fmt.Errorf("读取失败：%w", err))
		}
		// 符号链接优先当作逃逸（真实路径校验已在前一步挡住，这里是双保险）。
		if hdr.Typeflag == tar.TypeSymlink {
			return nil, fmt.Errorf("拒绝读取符号链接：%s", rel)
		}
		if !hdr.FileInfo().Mode().IsRegular() {
			continue
		}
		// 上限必须在这里挡：全量读进内存的是**本进程**，一个 2GB 文件能拖垮所有租户的沙箱。
		if hdr.Size > maxReadBytes {
			return nil, fmt.Errorf("%w: 文件 %s 有 %d MB，超过单次读取上限 %d MB；请用 shell.exec（sed/head）分段处理",
				domain.ErrTooLarge, rel, hdr.Size>>20, maxReadBytes>>20)
		}
		return io.ReadAll(tr)
	}
}

// WriteFile 原子写入：先写 .sb-tmp 再 mv，避免模型/进程读到半个文件。
func (c *Client) WriteFile(ctx context.Context, ref ports.WorkspaceRef, rel string, data []byte) error {
	if _, err := c.Ensure(ctx, ref); err != nil {
		return err
	}
	idx := strings.LastIndex(rel, "/")
	dir, base := "/workspace", rel
	if idx >= 0 {
		dir, base = "/workspace/"+rel[:idx], rel[idx+1:]
	}
	if dir != "/workspace" {
		// 父目录不存在时 mkdir -p（一次 exec，仅写工具走）。
		if _, err := c.Exec(ctx, ref, ports.ExecRequest{Argv: []string{"mkdir", "-p", dir}}); err != nil {
			return err
		}
	}
	tmp := ".sb-tmp-" + base
	if err := c.putArchive(ctx, ref, dir, tmp, data); err != nil {
		return err
	}
	res, err := c.Exec(ctx, ref, ports.ExecRequest{Argv: []string{"mv", "-f", dir + "/" + tmp, "/workspace/" + rel}})
	if err != nil {
		return err
	}
	if res.ExitCode != 0 {
		return fmt.Errorf("写入失败：%s", strings.TrimSpace(string(res.Stderr)))
	}
	return nil
}

func (c *Client) putArchive(ctx context.Context, ref ports.WorkspaceRef, dir, name string, data []byte) error {
	_, id, err := c.inspect(ctx, c.containerName(ref))
	if err != nil || id == "" {
		return fmt.Errorf("沙箱不存在")
	}
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	if err := tw.WriteHeader(&tar.Header{
		Name: name, Mode: 0o644, Size: int64(len(data)), Typeflag: tar.TypeReg,
		ModTime: time.Now(),
	}); err != nil {
		return err
	}
	if _, err := tw.Write(data); err != nil {
		return err
	}
	if err := tw.Close(); err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPut,
		c.baseURL+"/"+apiVersion+"/containers/"+id+"/archive?path="+url.QueryEscape(dir), &buf)
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/x-tar")
	resp, err := c.http.Do(req)
	if err != nil {
		return wrapUnavailable(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		return readStatusError(resp)
	}
	return nil
}

// ResolvePath 在容器内 realpath -m，拿到真实路径（挡符号链接逃逸）。
func (c *Client) ResolvePath(ctx context.Context, ref ports.WorkspaceRef, rel string) (string, error) {
	res, err := c.Exec(ctx, ref, ports.ExecRequest{Argv: []string{"realpath", "-m", "--", "/workspace/" + rel}})
	if err != nil {
		return "", err
	}
	if res.ExitCode != 0 {
		return "", fmt.Errorf("路径解析失败：%s", strings.TrimSpace(string(res.Stderr)))
	}
	return strings.TrimSpace(string(res.Stdout)), nil
}

// Idle 读 PG 里 status=ready 且超时未活动的会话（Reaper 第一段：停容器）。
func (c *Client) Idle(ctx context.Context, idleFor time.Duration, limit int) ([]ports.WorkspaceRef, error) {
	if c.sessions == nil {
		return nil, nil
	}
	rows, err := c.sessions.SessionsByStatus(ctx, "ready", time.Now().Add(-idleFor), limit)
	if err != nil {
		return nil, err
	}
	out := make([]ports.WorkspaceRef, 0, len(rows))
	for _, r := range rows {
		out = append(out, ports.WorkspaceRef{TenantID: r.TenantID, WorkspaceID: r.WorkspaceID})
	}
	return out, nil
}

// Stop 停止容器（命名卷保留，下次 Ensure 直接 start）。
func (c *Client) Stop(ctx context.Context, ref ports.WorkspaceRef) error {
	status, id, err := c.inspect(ctx, c.containerName(ref))
	if err != nil || status == "missing" || status == "exited" {
		return err
	}
	return c.do(ctx, http.MethodPost, "/containers/"+id+"/stop?t=5", nil, nil)
}

// Remove 删除容器与命名卷（保留期到了才调用）。
func (c *Client) Remove(ctx context.Context, ref ports.WorkspaceRef) error {
	_, id, err := c.inspect(ctx, c.containerName(ref))
	if err != nil {
		return err
	}
	if id != "" {
		if err := c.do(ctx, http.MethodDelete, "/containers/"+id+"?force=1&v=0", nil, nil); err != nil {
			return err
		}
	}
	// 卷单独删：容器删除时传 v=0，避免和「先归档再删」的顺序冲突（此处无需归档）。
	return c.do(ctx, http.MethodDelete, "/volumes/"+c.volumeName(ref), nil, nil)
}

// ---------- HTTP 细节 ----------

type statusError struct {
	Code int
	Msg  string
}

func (e *statusError) Error() string { return fmt.Sprintf("docker api %d: %s", e.Code, e.Msg) }

func (c *Client) do(ctx context.Context, method, path string, body any, out any) error {
	var rd io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return err
		}
		rd = bytes.NewReader(raw)
	}
	resp, err := c.raw(ctx, method, path, rd)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		return readStatusError(resp)
	}
	if out != nil {
		return json.NewDecoder(resp.Body).Decode(out)
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	return nil
}

func (c *Client) raw(ctx context.Context, method, path string, body io.Reader) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, method, c.baseURL+"/"+apiVersion+path, body)
	if err != nil {
		return nil, err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, wrapUnavailable(err)
	}
	return resp, nil
}

func readStatusError(resp *http.Response) error {
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	return &statusError{Code: resp.StatusCode, Msg: strings.TrimSpace(string(raw))}
}

// shortHash 给容器/卷名生成稳定短后缀（同一 workspace 永远映射到同一容器）。
func shortHash(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])[:16]
}

// wrapUnavailable 把「连不上 Docker」的错误统一包成 ports.ErrSandboxUnavailable，
// 让 app 层不必认识 Docker（分层：app 只 import domain + ports）。
func wrapUnavailable(err error) error {
	if err == nil || !isUnavailable(err) {
		return err
	}
	return fmt.Errorf("%w: %v", ports.ErrSandboxUnavailable, err)
}

// isUnavailable 判断错误是否属于「连不上 Docker」。
func isUnavailable(err error) bool {
	if err == nil {
		return false
	}
	var ne net.Error
	if errors.As(err, &ne) {
		return true
	}
	var oe *net.OpError
	if errors.As(err, &oe) {
		return true
	}
	// 不区分大小写：Docker Desktop / containerd 的措辞首字母时常是大写。
	msg := strings.ToLower(err.Error())
	for _, sig := range []string{"cannot connect", "connection refused", "no such file", "deadline exceeded", "dial unix"} {
		if strings.Contains(msg, sig) {
			return true
		}
	}
	return false
}

func (c *Client) WriteFiles(ctx context.Context, ref ports.WorkspaceRef, files map[string][]byte) error {
	if len(files) == 0 {
		return nil
	}
	if _, err := c.Ensure(ctx, ref); err != nil {
		return err
	}
	dirs := map[string]bool{}
	for rel := range files {
		if i := strings.LastIndex(rel, "/"); i > 0 {
			dirs["/workspace/"+rel[:i]] = true
		}
	}
	dirList := make([]string, 0, len(dirs))
	for d := range dirs {
		dirList = append(dirList, d)
	}
	if len(dirList) > 0 {
		if res, err := c.Exec(ctx, ref, ports.ExecRequest{
			Argv: append([]string{"mkdir", "-p"}, dirList...), Timeout: 60 * time.Second}); err != nil || res.ExitCode != 0 {
			return fmt.Errorf("批量建目录失败: %v", err)
		}
	}
	// 按目录分组的临时文件，一次 tar 一个目录。
	byDir := map[string]map[string][]byte{}
	renames := make([]string, 0, len(files)*2)
	for rel, data := range files {
		dir, base := "/workspace", rel
		if i := strings.LastIndex(rel, "/"); i > 0 {
			dir, base = "/workspace/"+rel[:i], rel[i+1:]
		}
		tmp := ".sb-sync-" + base
		if byDir[dir] == nil {
			byDir[dir] = map[string][]byte{}
		}
		byDir[dir][tmp] = data
		renames = append(renames, dir+"/"+tmp, "/workspace/"+rel)
	}
	for dir, entries := range byDir {
		if err := c.putArchiveMany(ctx, ref, dir, entries); err != nil {
			return err
		}
	}
	res, err := c.Exec(ctx, ref, ports.ExecRequest{
		Argv: append([]string{"sh", "-c",
			`while [ $# -gt 1 ]; do mv -f "$1" "$2" || exit 1; shift 2; done`, "sh"}, renames...),
		Timeout: 120 * time.Second})
	if err != nil {
		return err
	}
	if res.ExitCode != 0 {
		return fmt.Errorf("批量写入失败：%s", strings.TrimSpace(string(res.Stderr)))
	}
	return nil
}

// putArchiveMany 一次 tar 上传多个文件到同一目录（复用 putArchive 的 HTTP 细节）。
func (c *Client) putArchiveMany(ctx context.Context, ref ports.WorkspaceRef, dir string, entries map[string][]byte) error {
	_, id, err := c.inspect(ctx, c.containerName(ref))
	if err != nil || id == "" {
		return fmt.Errorf("沙箱不存在")
	}
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	for name, data := range entries {
		if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o644, Size: int64(len(data)),
			Typeflag: tar.TypeReg, ModTime: time.Now()}); err != nil {
			return err
		}
		if _, err := tw.Write(data); err != nil {
			return err
		}
	}
	if err := tw.Close(); err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPut,
		c.baseURL+"/"+apiVersion+"/containers/"+id+"/archive?path="+url.QueryEscape(dir), &buf)
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/x-tar")
	resp, err := c.http.Do(req)
	if err != nil {
		return wrapUnavailable(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		return readStatusError(resp)
	}
	return nil
}
