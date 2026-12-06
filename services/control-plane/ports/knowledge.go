package ports

import (
	"context"
	"errors"
)

// ErrDocNoCredentials 表示未配置飞书应用凭证：上层必须拒绝请求，不能静默跳过。
var ErrDocNoCredentials = errors.New("feishu: 未配置 app_id/app_secret")

// ErrDocForbidden 表示飞书拒绝读取（应用未开通该文档权限）。
var ErrDocForbidden = errors.New("feishu: 应用无权读取该文档")

// Doc 是一次外部文档拉取的结果（不含任何凭据）。
type Doc struct {
	Token    string
	Kind     string // docx | wiki
	Title    string
	Content  string
	Revision string
}

// DocFetcher 是外部文档读取端口（当期实现为飞书；测试用 fake）。
type DocFetcher interface {
	Fetch(ctx context.Context, link string) (*Doc, error)
}
