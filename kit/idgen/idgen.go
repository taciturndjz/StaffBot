// Package idgen 生成 UUIDv7（可排序）字符串（AGENTS §5.12）。
package idgen

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"strings"
	"time"
)

// New 返回 RFC 9562 UUIDv7：48 位毫秒时间戳 + 版本/variant + 随机。
func New() string {
	var b [16]byte
	ms := uint64(time.Now().UnixMilli())
	b[0] = byte(ms >> 40)
	b[1] = byte(ms >> 32)
	b[2] = byte(ms >> 24)
	b[3] = byte(ms >> 16)
	b[4] = byte(ms >> 8)
	b[5] = byte(ms)
	if _, err := rand.Read(b[6:]); err != nil {
		return fmt.Sprintf("00000000-0000-7000-8000-%012x", time.Now().UnixNano()&0xffffffffffff)
	}
	b[6] = 0x70 | (b[6] & 0x0f)
	b[8] = 0x80 | (b[8] & 0x3f)
	dst := make([]byte, 36)
	hex.Encode(dst[0:8], b[0:4])
	dst[8] = '-'
	hex.Encode(dst[9:13], b[4:6])
	dst[13] = '-'
	hex.Encode(dst[14:18], b[6:8])
	dst[18] = '-'
	hex.Encode(dst[19:23], b[8:10])
	dst[23] = '-'
	hex.Encode(dst[24:36], b[10:16])
	return string(dst)
}

// Short 返回**随机段**的末尾 n 位（去掉连字符），用于需要「短且唯一」的后缀。
//
// 不要用 New()[:n]：UUIDv7 的前缀是毫秒时间戳，同一分钟内生成的 ID 前缀相同
// （[:8] 对应 ~65s 一换），拿它当唯一后缀会在同一窗口内互相撞名（实测 409）。
func Short(n int) string {
	if n <= 0 || n > 12 {
		n = 12
	}
	id := strings.ReplaceAll(New(), "-", "")
	return id[len(id)-n:]
}

// Valid 粗校验 UUID 形态（用于拒绝明显非法 ID，避免 pgx 报 22P02）。
func Valid(s string) bool {
	if len(s) != 36 {
		return false
	}
	if s[8] != '-' || s[13] != '-' || s[18] != '-' || s[23] != '-' {
		return false
	}
	for i, r := range s {
		if i == 8 || i == 13 || i == 18 || i == 23 {
			continue
		}
		switch {
		case r >= '0' && r <= '9', r >= 'a' && r <= 'f', r >= 'A' && r <= 'F':
		default:
			return false
		}
	}
	return true
}
