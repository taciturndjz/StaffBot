package docker

import (
	"bytes"
	"encoding/binary"
	"io"
	"strings"
	"testing"
)

// chunkReader 每次只吐 n 字节：强制让 Docker 的 8 字节帧头/载荷跨读边界。
type chunkReader struct {
	data []byte
	n    int
}

func (r *chunkReader) Read(p []byte) (int, error) {
	if len(r.data) == 0 {
		return 0, io.EOF
	}
	n := r.n
	if n > len(r.data) {
		n = len(r.data)
	}
	if n > len(p) {
		n = len(p)
	}
	copy(p, r.data[:n])
	r.data = r.data[n:]
	return n, nil
}

func frame(stream byte, payload string) []byte {
	var buf bytes.Buffer
	buf.WriteByte(stream)
	buf.Write([]byte{0, 0, 0})
	var size [4]byte
	binary.BigEndian.PutUint32(size[:], uint32(len(payload)))
	buf.Write(size[:])
	buf.WriteString(payload)
	return buf.Bytes()
}

// Docker exec 的多路复用流是 8 字节头 + 载荷；帧必然跨读边界（32KB 缓冲、大输出）时，
// 旧实现会把跨界的帧**静默丢掉**——shell.exec 输出被截断而调用方看不出异常。
func TestDecodeExecStreamAcrossReadBoundaries(t *testing.T) {
	big := strings.Repeat("x", 5000)
	raw := append(frame(1, big), frame(2, "boom")...)
	raw = append(raw, frame(1, "tail")...)

	for _, chunk := range []int{1, 3, 7, 8, 9, 100, len(raw)} {
		var stdout, stderr bytes.Buffer
		if err := decodeExecStream(&chunkReader{data: append([]byte{}, raw...), n: chunk}, &stdout, &stderr); err != nil {
			t.Fatalf("chunk=%d: %v", chunk, err)
		}
		if stdout.String() != big+"tail" {
			t.Fatalf("chunk=%d: stdout 被破坏（长度 %d，期望 %d）", chunk, stdout.Len(), len(big)+4)
		}
		if stderr.String() != "boom" {
			t.Fatalf("chunk=%d: stderr=%q", chunk, stderr.String())
		}
	}
}
