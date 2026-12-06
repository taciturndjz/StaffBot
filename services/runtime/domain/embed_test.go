package domain

import (
	"math"
	"strings"
	"testing"
)

// 向量化的三个硬要求：确定性、维度对齐迁移、相似文本比无关文本更近。
func TestLocalVectorDeterministicAndAligned(t *testing.T) {
	a := LocalVector("真空系统告警排查")
	b := LocalVector("真空系统告警排查")
	if len(a) != MemoryDim {
		t.Fatalf("维度必须等于迁移里的 vector(%d)，实际 %d", MemoryDim, len(a))
	}
	if len(b) != len(a) {
		t.Fatal("同文本两次调用维度不一致")
	}
	for i := range a {
		if a[i] != b[i] {
			t.Fatalf("必须确定性（同文本同向量），第 %d 维不同: %v vs %v", i, a[i], b[i])
		}
	}
	// L2 归一化：模长 1（点积即余弦，排序口径与 pgvector 的 <=> 一致）。
	var sq float64
	for _, v := range a {
		sq += float64(v) * float64(v)
	}
	if math.Abs(math.Sqrt(sq)-1) > 1e-5 {
		t.Fatalf("向量应 L2 归一化，模长 %f", math.Sqrt(sq))
	}
}

func TestLocalVectorSimilarityOrdering(t *testing.T) {
	q := LocalVector("真空系统告警")
	related := LocalVector("真空系统有 3 条告警")
	unrelated := LocalVector("食堂今晚供应面条")
	dot := func(x, y []float32) float64 {
		var s float64
		for i := range x {
			s += float64(x[i]) * float64(y[i])
		}
		return s
	}
	if dot(q, related) <= dot(q, unrelated) {
		t.Fatalf("相关文本应比无关文本更近: related=%f unrelated=%f", dot(q, related), dot(q, unrelated))
	}
}

func TestMemoryVectorLiteralRoundTripShape(t *testing.T) {
	lit := MemoryVectorLiteral(LocalVector("住宿标准"))
	if !strings.HasPrefix(lit, "[") || !strings.HasSuffix(lit, "]") {
		t.Fatalf("pgvector 字面量格式不对: %s", lit)
	}
	if n := strings.Count(lit, ",") + 1; n != MemoryDim {
		t.Fatalf("分量数应为 %d，实际 %d", MemoryDim, n)
	}
	// 不该出现 "0.10000000149011612" 这类噪声（撑大 SQL，且无信息量）。
	if strings.Contains(lit, "000000001") {
		t.Fatalf("浮点应短写: %s", lit[:80])
	}
	if MemoryVectorLiteral(nil) != "" {
		t.Fatal("空向量应返回空串（由 NULLIF 落 NULL，不写脏向量）")
	}
}
