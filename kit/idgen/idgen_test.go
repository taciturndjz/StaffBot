package idgen

import "testing"

// UUIDv7 前缀是时间戳：短后缀必须取随机尾部，否则同一分钟内会撞。
func TestShortUsesRandomTail(t *testing.T) {
	a, b := Short(8), Short(8)
	if a == b {
		t.Fatalf("同一毫秒内两次 Short(8) 撞了：%q", a)
	}
	if len(a) != 8 {
		t.Fatalf("长度应为 8：%q", a)
	}
	if Short(0) == "" || len(Short(0)) != 12 {
		t.Fatal("非法长度应回落 12")
	}
}
