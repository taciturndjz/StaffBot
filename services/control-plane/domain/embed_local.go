package domain

import (
	"context"
	"hash/fnv"
	"math"
	"strings"
)

// LocalDim 与迁移里的 vector(384) 绑定；换远端模型（如 1536 维）必须同时改迁移。
const LocalDim = 384

// LocalEmbedder 是字符 unigram + bigram 的哈希向量（带 sublinear 权重，L2 归一化）。
// 同一文本必得同一向量（无随机性），所以幂等重建与单测都成立。
// ponytail: 这是「词面相似」不是语义相似（同义改写召回不到）；配 SB_EMBED_* 后换远端模型即可，
// 检索链路（切片/入库/top-k/ACL 下推）完全不变，所以先不引更多依赖。
type LocalEmbedder struct{}

func (LocalEmbedder) Dim() int { return LocalDim }

func (LocalEmbedder) Embed(_ context.Context, texts []string) ([][]float32, error) {
	out := make([][]float32, 0, len(texts))
	for _, t := range texts {
		out = append(out, LocalVector(t))
	}
	return out, nil
}

// LocalVector 把一段文本映射成 LocalDim 维单位向量。
func LocalVector(text string) []float32 {
	vec := make([]float32, LocalDim)
	runes := []rune(strings.ToLower(strings.Join(strings.Fields(text), " ")))
	add := func(tok string, w float32) {
		h := fnv.New32a()
		_, _ = h.Write([]byte(tok))
		sum := h.Sum32()
		if sum&(1<<31) != 0 {
			w = -w
		}
		vec[int(sum%LocalDim)] += w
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
