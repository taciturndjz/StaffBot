package app

import "testing"

// trigger-svc 的错误码透传（B4）：
// 4xx + SB-TRG-* 必须原样到用户面前；5xx / 非 JSON / 陌生码一律不接管（由调用方 503 兜底）。
// 变异自证：把 decodeUpstreamError 改成恒返回 nil，本用例全红（400/404/409/422 都会变 503）。
func TestDecodeUpstreamError(t *testing.T) {
	cases := []struct {
		name   string
		status int
		body   string
		want   bool
		code   string
	}{
		{"400 cron 非法", 400, `{"code":"SB-TRG-1003","message":"cron 表达式不合法"}`, true, "SB-TRG-1003"},
		{"404 任务不存在", 404, `{"code":"SB-TRG-1004","message":"任务不存在"}`, true, "SB-TRG-1004"},
		{"409 转交次数超限", 409, `{"code":"SB-TRG-1011","message":"触发次数已达上限"}`, true, "SB-TRG-1011"},
		{"422 时区非法", 422, `{"code":"SB-TRG-1005","message":"timezone 非法"}`, true, "SB-TRG-1005"},
		// 下面这些不该被透传：5xx 是上游故障，非 JSON 是网关页，陌生码不属于我们的契约。
		{"500 上游故障", 500, `{"code":"SB-TRG-1001","message":"boom"}`, false, ""},
		{"4xx 但码不属于 trigger", 400, `{"code":"SB-AUTHZ-1002","message":"no"}`, false, ""},
		{"4xx 但体不是 JSON", 400, `<html>bad gateway</html>`, false, ""},
		{"4xx 但缺 code", 409, `{"message":"conflict"}`, false, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := decodeUpstreamError(tc.status, []byte(tc.body))
			if !tc.want {
				if got != nil {
					t.Fatalf("不该透传，却得到 %+v", got)
				}
				return
			}
			if got == nil {
				t.Fatal("应透传，却返回 nil")
			}
			if got.Status != tc.status || got.Code != tc.code {
				t.Fatalf("期望 %d/%s，得到 %d/%s", tc.status, tc.code, got.Status, got.Code)
			}
			if got.Message == "" {
				t.Fatal("透传必须带文案（空文案等于把用户丢回黑箱）")
			}
		})
	}
}
