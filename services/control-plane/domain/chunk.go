package domain

import (
	"context"
	"strings"
	"unicode/utf8"
)

// Chunk 是知识源的一段切片（标题 + 正文），是向量检索的最小单位。
// Ord 是段内序号，保证同一 source 的切片顺序稳定（重建索引时可用于对比）。
type Chunk struct {
	Ord     int
	Heading string
	Text    string
}

// Embedder 是向量化端口（实现：adapters/embed 的本地哈希 / OpenAI 兼容 HTTP）。
// Dim 必须与 cp.knowledge_chunk.embedding 的 vector(N) 一致。
type Embedder interface {
	Dim() int
	Embed(ctx context.Context, texts []string) ([][]float32, error)
}

// RetrievedChunk 是检索结果（带来源与分数，供拼提示词与审计）。
type RetrievedChunk struct {
	SourceID string
	Title    string
	Heading  string
	Text     string
	Score    float64
}

// ChunkMarkdown 把 Markdown 正文切成检索片段（纯函数，无 IO）：
//   - 先按标题（# / ## …）分节，标题作为 Heading；
//   - 节内按空行分段，贪心打包到 maxRunes；
//   - 单段超长时硬切，并保留 overlap 个字符的重叠，避免答案被切断。
//
// 没有标题的正文整体视为一节（Heading 为空）。
func ChunkMarkdown(md string, maxRunes, overlap int) []Chunk {
	if maxRunes <= 0 {
		maxRunes = 800
	}
	if overlap < 0 || overlap >= maxRunes {
		overlap = maxRunes / 8
	}
	md = strings.ReplaceAll(strings.ReplaceAll(md, "\r\n", "\n"), "\r", "\n")
	if strings.TrimSpace(md) == "" {
		return nil
	}

	var out []Chunk
	flush := func(heading string, paras []string) {
		for _, text := range packParas(paras, maxRunes, overlap) {
			out = append(out, Chunk{Ord: len(out), Heading: heading, Text: text})
		}
	}

	var heading string
	var paras []string
	for _, block := range strings.Split(md, "\n\n") {
		block = strings.TrimSpace(block)
		if block == "" {
			continue
		}
		// 一个 block 里可能同时含标题与其后正文，拆成「标题行 + 剩余」。
		for block != "" {
			line, rest, _ := strings.Cut(block, "\n")
			if h, ok := headingOf(line); ok {
				flush(heading, paras)
				heading, paras = h, nil
				block = strings.TrimSpace(rest)
				continue
			}
			paras = append(paras, block)
			block = ""
		}
	}
	flush(heading, paras)
	return out
}

// headingOf 识别 Markdown 标题行（1~6 个 # 后接空格）。
func headingOf(line string) (string, bool) {
	line = strings.TrimSpace(line)
	n := 0
	for n < len(line) && line[n] == '#' {
		n++
	}
	if n == 0 || n > 6 || n >= len(line) || line[n] != ' ' {
		return "", false
	}
	return strings.TrimSpace(line[n:]), true
}

// packParas 把段落贪心打包成不超过 maxRunes 的片段；超长段落硬切并带 overlap。
func packParas(paras []string, maxRunes, overlap int) []string {
	var out []string
	var cur []string
	curLen := 0
	flush := func() {
		if curLen > 0 {
			out = append(out, strings.Join(cur, "\n\n"))
			cur, curLen = nil, 0
		}
	}
	for _, p := range paras {
		n := utf8.RuneCountInString(p)
		if n > maxRunes {
			flush()
			out = append(out, hardSplit(p, maxRunes, overlap)...)
			continue
		}
		if curLen > 0 && curLen+2+n > maxRunes {
			flush()
		}
		if curLen > 0 {
			curLen += 2
		}
		cur = append(cur, p)
		curLen += n
	}
	flush()
	return out
}

// hardSplit 按 rune 硬切超长段落，相邻片段重叠 overlap 个字符。
func hardSplit(s string, maxRunes, overlap int) []string {
	runes := []rune(s)
	step := maxRunes - overlap
	if step <= 0 {
		step = maxRunes
	}
	var out []string
	for start := 0; start < len(runes); start += step {
		end := min(start+maxRunes, len(runes))
		out = append(out, string(runes[start:end]))
		if end == len(runes) {
			break
		}
	}
	return out
}
