package app

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"time"
)

// internalCall 是「内网服务调用」的唯一实现（trigger-svc / im-gateway）：
// 拼 URL + X-SB-Internal 共享密钥 + 6s 超时兜底 + 读回 body。
// 只被 HTTPTrigger / HTTPNotifier 复用；不留抽象层，新增一个内网调用直接调它。
func internalCall(ctx context.Context, method, baseURL, path, secret string, header map[string]string,
	client *http.Client, body any) ([]byte, int, error) {
	var rdr io.Reader = http.NoBody
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return nil, 0, err
		}
		rdr = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, strings.TrimRight(baseURL, "/")+path, rdr)
	if err != nil {
		return nil, 0, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-SB-Internal", secret)
	for k, v := range header {
		if v != "" {
			req.Header.Set(k, v)
		}
	}
	if client == nil {
		client = &http.Client{Timeout: 6 * time.Second}
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, 0, err
	}
	defer resp.Body.Close()
	buf := new(bytes.Buffer)
	_, _ = buf.ReadFrom(resp.Body)
	return buf.Bytes(), resp.StatusCode, nil
}

// decodeUpstreamError 把上游（trigger-svc）的 4xx 错误体**原样透传**成 AppError。
//
// 为什么必须透传：`SB-TRG-*` 是 trigger-svc 对用户的解释（cron 不合法 / 任务不存在 /
// 转交次数超限…）。一律压成 503「服务暂不可用」会让用户永远不知道自己做错了什么，
// 也让前端没法区分「我传错了」和「服务挂了」。
//
// 只认 4xx + `SB-TRG-*` + 合法 {code,message}：5xx / 非 JSON / 陌生错误码返回 nil，
// 由调用方走原有 503 兜底 —— 透传别家服务的内部错误码会把边界搅浑。
func decodeUpstreamError(status int, body []byte) *AppError {
	if status < 400 || status >= 500 {
		return nil
	}
	var e struct {
		Code    string `json:"code"`
		Message string `json:"message"`
	}
	if err := json.Unmarshal(body, &e); err != nil {
		return nil
	}
	if !strings.HasPrefix(e.Code, "SB-TRG-") {
		return nil
	}
	msg := strings.TrimSpace(e.Message)
	if msg == "" {
		msg = "触发服务拒绝了该请求"
	}
	return Err(status, e.Code, msg)
}
