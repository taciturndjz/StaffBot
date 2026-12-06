package domain

import (
	"errors"
	"fmt"
	"net/url"
	"strings"
)

// ParseFeishuLink 从飞书链接里取出 (kind, token)。支持 /docx/<token>、/wiki/<token>、裸 token。
func ParseFeishuLink(raw string) (kind, token string, err error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", "", errors.New("链接为空")
	}
	if !strings.Contains(s, "://") && !strings.Contains(s, "/") {
		return "docx", s, nil
	}
	u, perr := url.Parse(s)
	if perr != nil {
		return "", "", fmt.Errorf("链接无法解析: %w", perr)
	}
	parts := strings.Split(strings.Trim(u.Path, "/"), "/")
	for i := 0; i+1 < len(parts); i++ {
		switch parts[i] {
		case "docx", "docs":
			return "docx", parts[i+1], nil
		case "wiki":
			return "wiki", parts[i+1], nil
		}
	}
	return "", "", errors.New("只支持 /docx/ 或 /wiki/ 链接")
}

// KnowledgeSource 是外部知识源（当期只有飞书文档）：正文以快照形式落库，
// Agent 保存时展开进 DSL 的 llm.system。快照而非活引用，保证已发布版本可回放。
// Markdown 不上 JSON：列表/详情都不需要正文，只用 Chars 表达体量。
type KnowledgeSource struct {
	ID        string `json:"id"`
	TenantID  string `json:"tenant_id"`
	Provider  string `json:"provider"`
	Target    string `json:"target"`
	Kind      string `json:"kind"`
	Title     string `json:"title"`
	Markdown  string `json:"-"`
	Chars     int    `json:"chars"`
	Chunks    int    `json:"chunks"`
	Revision  string `json:"revision"`
	Status    string `json:"status"`
	Error     string `json:"error,omitempty"`
	CreatedBy string `json:"created_by,omitempty"`
	CreatedAt string `json:"created_at"`
	SyncedAt  string `json:"synced_at"`
}

// IMNotifyConfig 是 IM 通知出口（渠道 + 群）。
type IMNotifyConfig struct {
	ID                string `json:"id"`
	TenantID          string `json:"-"`
	ChannelID         string `json:"channel_id"`
	ChatID            string `json:"chat_id"`
	ChatName          string `json:"chat_name"`
	OnApprovalCreated bool   `json:"on_approval_created"`
	OnApprovalDecided bool   `json:"on_approval_decided"`
	Enabled           bool   `json:"enabled"`
	CreatedAt         string `json:"created_at"`
}
