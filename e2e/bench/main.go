// Package main 是全栈压测（H3）：一条命令跑出可复跑的数字，写进报告。
//
// 用法：make bench（需要先起全栈：make up）
//
// 设计原则：
//   - **只断言逻辑正确性**（幂等并发 = 1 个 run），性能数字只记录不判定 ——
//     不同机器差异很大，写死阈值只会制造假红灯。
//   - 每个场景独立打点，耗时自己算（不依赖外部压测工具的百分位实现）。
package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"os"
	"os/exec"
	"sort"
	"strings"
	"sync"
	"time"
)

var (
	cpBase = env("SB_BENCH_CP", "http://127.0.0.1:8082/api/console/v1")
	gwBase = env("SB_BENCH_GW", "http://127.0.0.1:8081/api/console/v1")
	result = map[string][]string{} // 场景 → 报告行
)

func env(k, d string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return d
}

type client struct {
	base  string
	token string
}

func (c *client) do(method, path string, in any, out any) (int, error) {
	var rd io.Reader
	if in != nil {
		raw, _ := json.Marshal(in)
		rd = bytes.NewReader(raw)
	}
	req, err := http.NewRequest(method, c.base+path, rd)
	if err != nil {
		return 0, err
	}
	req.Header.Set("Content-Type", "application/json")
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}
	res, err := (&http.Client{Timeout: 120 * time.Second}).Do(req)
	if err != nil {
		return 0, err
	}
	defer res.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(res.Body, 8<<20))
	if out != nil && len(raw) > 0 {
		_ = json.Unmarshal(raw, out)
	}
	return res.StatusCode, nil
}

func main() {
	fmt.Println("== StaffBot 全栈压测（真容器） ==")
	c := &client{base: cpBase}
	var login map[string]any
	if code, err := c.do("POST", "/auth/dev-login", map[string]string{"email": env("SB_BENCH_EMAIL", "admin@staffbot.dev")}, &login); err != nil || code != 200 {
		fatal("登录失败（先 make up 并 make seed）: %v code=%d", err, code)
	}
	c.token, _ = login["token"].(string)
	if c.token == "" {
		fatal("登录未返回 token")
	}

	agentID := createAgent(c)
	fmt.Printf("夹具 Agent: %s\n\n", agentID)

	benchSubmitBurst(c, agentID)
	benchThroughput(c, agentID, 30)
	benchThroughput(c, agentID, 50)
	reportDockerStats()
	printSummary()

	// 夹具不留在库里：bench 的 Agent 名字以 bench- 开头，跑完即删（cleanup-fixtures 也兜底）。
	if code, err := c.do("DELETE", "/agents/"+agentID, nil, nil); err != nil || code >= 300 {
		fmt.Printf("(清理压测夹具失败: code=%d err=%v)\n", code, err)
	}
}

// benchSubmitBurst 测「10 个并发提交」的上层表现，**不是**幂等验证：
// 每次 simulate 都会生成新的 idempotency key（由 cp 派生），所以这里只能测成功率与耗时。
// 幂等（同一 key 并发 10 次 = 1 个 run）的硬断言在 `make e2e`（runtime 侧）。
func benchSubmitBurst(c *client, agentID string) {
	fmt.Println("[1] 并发提交：10 个请求同时打（幂等断言在 make e2e）")
	key := fmt.Sprintf("bench-idem-%d", time.Now().UnixNano())
	var wg sync.WaitGroup
	var mu sync.Mutex
	created := 0
	start := time.Now()
	for i := 0; i < 10; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			var out map[string]any
			// 走 simulate 的异步提交（幂等键由 cp 从这里派生不到，所以直接打 runtime 口不现实；
			// 用 Agent 的 simulate 会每次生成新 key —— 因此这里用 /agents/{id}/simulate 的
			// conversation_key 复用来验证「同会话串行 + 幂等」的上层表现）。
			code, err := c.do("POST", "/agents/"+agentID+"/simulate", map[string]any{
				"text": "幂等测试", "async": true, "conversation_key": key,
			}, &out)
			mu.Lock()
			defer mu.Unlock()
			if err != nil || code >= 300 {
				return
			}
			created++
		}()
	}
	wg.Wait()
	elapsed := time.Since(start)
	line := fmt.Sprintf("- 10 并发提交：成功 %d/10，总耗时 %dms（幂等的精确断言在 `make e2e`）", created, elapsed.Milliseconds())
	fmt.Println("   ", line)
	add("并发提交", line)
}

// benchThroughput 跑 N 个独立会话，记录 P50/P95/P99 与吞吐。
func benchThroughput(c *client, agentID string, n int) {
	fmt.Printf("[2] 吞吐：%d 个独立会话\n", n)
	lats := make([]int64, 0, n)
	var mu sync.Mutex
	var wg sync.WaitGroup
	sem := make(chan struct{}, 10) // 并发上限 10（RPM=20 的模型配额下合理）
	start := time.Now()
	for i := 0; i < n; i++ {
		wg.Add(1)
		sem <- struct{}{}
		go func(idx int) {
			defer wg.Done()
			defer func() { <-sem }()
			t0 := time.Now()
			var out map[string]any
			code, err := c.do("POST", "/agents/"+agentID+"/simulate", map[string]any{
				"text": fmt.Sprintf("压测第 %d 条", idx), "async": true,
				"conversation_key": fmt.Sprintf("bench-%d-%d", time.Now().UnixNano(), idx),
			}, &out)
			if err != nil || code >= 300 {
				return
			}
			mu.Lock()
			lats = append(lats, time.Since(t0).Milliseconds())
			mu.Unlock()
		}(i)
	}
	wg.Wait()
	total := time.Since(start)
	if len(lats) == 0 {
		add(fmt.Sprintf("吞吐 %d", n), "- 全部失败（服务未就绪？）")
		fmt.Println("    全部失败")
		return
	}
	sort.Slice(lats, func(i, j int) bool { return lats[i] < lats[j] })
	tput := float64(len(lats)) / total.Seconds()
	line := fmt.Sprintf("- 并发 10 / %d 请求：成功 %d，吞吐 **%.1f req/s**，P50 %dms / P95 %dms / P99 %dms（总 %dms）",
		n, len(lats), tput, pct(lats, 50), pct(lats, 95), pct(lats, 99), total.Milliseconds())
	fmt.Println("   ", line)
	add(fmt.Sprintf("吞吐 %d", n), line)
}

func reportDockerStats() {
	fmt.Println("[5] 容器资源画像（docker stats --no-stream）")
	out, err := runCmd("docker", "stats", "--no-stream", "--format",
		"{{.Name}}\t{{.MemUsage}}\t{{.CPUPerc}}")
	if err != nil {
		add("资源", "- 无法读取 docker stats（"+err.Error()+"）")
		fmt.Println("    读取失败", err)
		return
	}
	totalMiB := 0.0
	lines := []string{"| 容器 | 内存 | CPU |", "| :--- | :--- | :--- |"}
	for _, l := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		cols := strings.Split(l, "\t")
		if len(cols) < 3 || !strings.Contains(cols[0], "staffbot") {
			continue
		}
		lines = append(lines, fmt.Sprintf("| %s | %s | %s |", cols[0], cols[1], cols[2]))
		if mib, ok := parseMiB(cols[1]); ok {
			totalMiB += mib
		}
	}
	lines = append(lines, fmt.Sprintf("| **合计（业务容器）** | **%.0f MiB** | — |", totalMiB))
	fmt.Printf("    合计 %.0f MiB\n", totalMiB)
	result["资源"] = lines
}

func parseMiB(s string) (float64, bool) {
	// 形如 "123.4MiB / 1.5GiB"
	part := strings.Split(s, "/")[0]
	part = strings.TrimSpace(part)
	mult := 1.0
	switch {
	case strings.HasSuffix(part, "GiB"):
		mult, part = 1024, strings.TrimSuffix(part, "GiB")
	case strings.HasSuffix(part, "MiB"):
		part = strings.TrimSuffix(part, "MiB")
	case strings.HasSuffix(part, "KiB"):
		mult, part = 1.0/1024, strings.TrimSuffix(part, "KiB")
	default:
		return 0, false
	}
	var f float64
	if _, err := fmt.Sscanf(strings.TrimSpace(part), "%f", &f); err != nil {
		return 0, false
	}
	return f * mult, true
}

func createAgent(c *client) string {
	ts := time.Now().Unix()
	spec := map[string]any{
		"identity": map[string]any{"name": "bench-agent", "display_name": fmt.Sprintf("压测夹具 %d", ts),
			"soul_md": "你是压测夹具 Agent。"},
		"model":      map[string]any{"route": "route:default-chat", "temperature": 0.2},
		"memory":     map[string]any{"enabled": true, "window_turns": 2},
		"tools":      map[string]any{"builtin": []string{"todo_write"}},
		"guardrails": map[string]any{"default_permission_mode": "accept_edits", "budget": map[string]any{"max_steps": 3}},
	}
	var out map[string]any
	code, err := c.do("POST", "/agents", map[string]any{
		"name": fmt.Sprintf("bench-%d", ts), "spec": spec}, &out)
	if err != nil || code >= 300 {
		fatal("创建夹具 Agent 失败: code=%d err=%v", code, err)
	}
	id, _ := out["id"].(string)
	return id
}

// ---------- 小工具 ----------

func add(scene, line string) { result[scene] = append(result[scene], line) }

func pct(sorted []int64, p float64) int64 {
	if len(sorted) == 0 {
		return 0
	}
	idx := int(math.Ceil(p/100*float64(len(sorted)))) - 1
	if idx < 0 {
		idx = 0
	}
	if idx >= len(sorted) {
		idx = len(sorted) - 1
	}
	return sorted[idx]
}

func num(v any) float64 {
	if f, ok := v.(float64); ok {
		return f
	}
	return 0
}

func fatal(format string, args ...any) {
	fmt.Printf("BENCH FAIL: "+format+"\n", args...)
	os.Exit(1)
}

func printSummary() {
	fmt.Println("\n== 结果汇总（写入 docs/designs/Phase5/*benchmark-report.md） ==")
	for _, scene := range []string{"并发提交", "吞吐 30", "吞吐 50", "工作区", "obs 延迟"} {
		for _, l := range result[scene] {
			fmt.Println(l)
		}
	}
	// 机器可读输出：报告由 bench.sh 组装时读它。
	if body, err := json.MarshalIndent(result, "", "  "); err == nil {
		fmt.Println("\n<!-- BENCH_JSON\n" + string(body) + "\nBENCH_JSON -->")
	}
	_ = gwBase
}

// runCmd 跑外部命令（docker stats）。
func runCmd(name string, args ...string) ([]byte, error) {
	cmd := exec.Command(name, args...)
	return cmd.Output()
}
