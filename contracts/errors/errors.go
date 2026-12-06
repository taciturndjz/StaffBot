// Package errors 定义跨服务统一的错误形态（契约 §1、§8）。
// 对外只暴露稳定错误码 SB-<DOMAIN>-<4位>，内部细节留在 Details 与 trace。
package errors

import (
	"errors"
	"fmt"
)

// Category 决定对外映射的 HTTP/gRPC 状态码。
const (
	Invalid          = "invalid"           // 422 / INVALID_ARGUMENT
	Unauthenticated  = "unauthenticated"   // 401 / UNAUTHENTICATED
	PermissionDenied = "permission_denied" // 403 / PERMISSION_DENIED
	NotFound         = "not_found"         // 404 / NOT_FOUND
	Conflict         = "conflict"          // 409 / ABORTED
	Exhausted        = "exhausted"         // 429 / RESOURCE_EXHAUSTED
	Deadline         = "deadline"          // 504 / DEADLINE_EXCEEDED
	Unavailable      = "unavailable"       // 503 / UNAVAILABLE
	Internal         = "internal"          // 500 / INTERNAL
)

// Error 是服务边界上唯一允许外传的错误类型。
type Error struct {
	Code      string // SB-DSL-1003
	Category  string // 见上方常量
	Retryable bool
	Message   string
	Details   []map[string]any // 逐条校验错误等结构化补充
	Err       error            // 内部原因，不对外序列化
}

func (e *Error) Error() string {
	if e.Err != nil {
		return fmt.Sprintf("%s: %s: %v", e.Code, e.Message, e.Err)
	}
	return fmt.Sprintf("%s: %s", e.Code, e.Message)
}

func (e *Error) Unwrap() error { return e.Err }

// New 构造一个不可重试错误；需要重试语义时显式设置 Retryable。
func New(code, category, message string) *Error {
	return &Error{Code: code, Category: category, Message: message}
}

// Wrap 保留内部原因，用于日志与 trace；对外序列化时丢弃 Err。
func Wrap(code, category, message string, err error) *Error {
	return &Error{Code: code, Category: category, Message: message, Err: err}
}

// As 取出链上的 *Error。
func As(err error) (*Error, bool) {
	var e *Error
	ok := errors.As(err, &e)
	return e, ok
}
