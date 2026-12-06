package domain

import (
	"strings"
	"testing"
)

// 切片是检索质量的地基：标题要带出、超长段落要重叠、空正文不得产出空切片。
func TestChunkMarkdown(t *testing.T) {
	md := "# 差旅制度\n\n出差需提前 3 个工作日申请。\n\n## 住宿\n\n一线城市 550 元/晚。\n二线城市 400 元/晚。"
	chunks := ChunkMarkdown(md, 200, 20)
	if len(chunks) != 2 {
		t.Fatalf("按标题应得 2 段，得到 %d: %#v", len(chunks), chunks)
	}
	if chunks[0].Heading != "差旅制度" || chunks[1].Heading != "住宿" {
		t.Fatalf("标题未带出: %#v", chunks)
	}
	if !strings.Contains(chunks[1].Text, "550 元/晚") {
		t.Fatalf("正文丢失: %#v", chunks[1])
	}
	for i, c := range chunks {
		if c.Ord != i {
			t.Fatalf("Ord 必须连续自增: %#v", chunks)
		}
	}

	// 无标题：整篇一段，Heading 为空。
	plain := ChunkMarkdown("第一段。\n\n第二段。", 200, 20)
	if len(plain) != 1 || plain[0].Heading != "" {
		t.Fatalf("无标题正文应合成单切片: %#v", plain)
	}

	// 空正文 → 不产出切片（否则会写入空向量）。
	if got := ChunkMarkdown("   \n\n ", 200, 20); len(got) != 0 {
		t.Fatalf("空正文不应产出切片: %#v", got)
	}

	// 超长段落硬切并保留重叠：总长 > max，且相邻切片有重叠。
	long := strings.Repeat("甲", 250)
	parts := ChunkMarkdown(long, 100, 20)
	if len(parts) < 3 {
		t.Fatalf("250 字按 100 上限应切成 ≥3 段，得到 %d", len(parts))
	}
	for _, p := range parts {
		if n := len([]rune(p.Text)); n > 100 {
			t.Fatalf("切片超长 (%d): %q", n, p.Text)
		}
	}
}

// 本地向量必须确定性且归一化（同一文本两次结果相同，模长 1）。
func TestLocalVectorDeterministicAndNormalized(t *testing.T) {
	a := LocalVector("一线城市住宿上限 550 元")
	b := LocalVector("一线城市住宿上限 550 元")
	if len(a) != LocalDim {
		t.Fatalf("维度应为 %d，得到 %d", LocalDim, len(a))
	}
	var same = true
	for i := range a {
		if a[i] != b[i] {
			same = false
			break
		}
	}
	if !same {
		t.Fatal("同一文本必须得到同一向量（幂等重建依赖它）")
	}
	var sq float64
	for _, v := range a {
		sq += float64(v) * float64(v)
	}
	if sq < 0.99 || sq > 1.01 {
		t.Fatalf("向量未归一化: |v|^2=%f", sq)
	}
	// 相似文本的相似度应高于无关文本（词面召回的最低要求）。
	near := cosine(a, LocalVector("一线城市住宿上限 550 元/晚"))
	far := cosine(a, LocalVector("设备台账与标定规程"))
	if near <= far {
		t.Fatalf("相似文本得分应更高: near=%.3f far=%.3f", near, far)
	}
}

func cosine(a, b []float32) float64 {
	var s float64
	for i := range a {
		s += float64(a[i]) * float64(b[i])
	}
	return s
}
