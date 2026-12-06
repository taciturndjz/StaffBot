package domain

import (
	"hash/fnv"
	"math"
	"strconv"
	"strings"
)

// MemoryDim 与迁移 `rt/0007` 的 vector(384) 绑定；换远端 embedding（如 1536 维）必须同时改迁移。
//
// 与 cp.knowledge_chunk 的 LocalDim/算法**同口径**（同一维数、同一 unigram+bigram 哈希）：
// 服务边界禁止跨服务 import，所以这里是刻意的平行实现，改一处必须改两处。
const MemoryDim = 384

// LocalVector 把一段文本映射成 MemoryDim 维单位向量（确定性，无随机性）。
//
// 诚实说明：这是**词面**相似（字符 unigram + bigram 哈希），不是语义相似。
// 它的价值在于 ① 与知识库同口径铺好链路 ② 配 SB_EMBED_* 后只换 embedder 实现
// ③ 混合排序（向量 + 词面加权）今天就能多召回一部分「部分字匹配」的记忆。
func LocalVector(text string) []float32 {
	vec := make([]float32, MemoryDim)
	runes := []rune(strings.ToLower(strings.Join(strings.Fields(text), " ")))
	add := func(tok string, w float32) {
		h := fnv.New32a()
		_, _ = h.Write([]byte(tok))
		sum := h.Sum32()
		if sum&(1<<31) != 0 {
			w = -w
		}
		vec[int(sum%MemoryDim)] += w
	}
	for i, r := range runes {
		add(string(r), 1)
		if i+1 < len(runes) {
			add(string(r)+string(runes[i+1]), 1.6)
		}
	}
	var sq float64
	for _, v := range vec {
		sq += float64(v) * float64(v)
	}
	if sq == 0 {
		return vec
	}
	inv := float32(1 / math.Sqrt(sq))
	for i := range vec {
		vec[i] *= inv
	}
	return vec
}

// MemoryVectorLiteral 把向量转成 pgvector 字面量（"[0.1,0.2,...]"）。
func MemoryVectorLiteral(vec []float32) string {
	if len(vec) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteByte('[')
	for i, v := range vec {
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteString(trimFloat(v))
	}
	b.WriteByte(']')
	return b.String()
}

// trimFloat 用最短可回读的形式写浮点（避免 "0.10000000149011612" 这种噪声撑大 SQL）。
// 精度 7 对 float32 足够：pgvector 按 double 解析，误差在 1e-7 量级，不影响排序。
func trimFloat(v float32) string {
	return strconv.FormatFloat(float64(v), 'g', 7, 32)
}
