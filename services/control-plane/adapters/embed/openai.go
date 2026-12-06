package embed

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// ErrNotConfigured 表示没有可用的远端 embed 端点（装配根应回退 domain.LocalEmbedder）。
var ErrNotConfigured = errors.New("embed: 未配置 embedding 端点")

// OpenAI 调任意 OpenAI 兼容 /embeddings（OpenAI / 智谱 / bge-server / Ollama 均可）。
type OpenAI struct {
	BaseURL string // 例：https://api.openai.com/v1 或 http://host.docker.internal:11434/v1
	APIKey  string
	Model   string // 例：text-embedding-3-small
	DimN    int    // 期望维度；必须与 DB 的 vector(N) 一致
	HTTP    *http.Client
}

func (o *OpenAI) Dim() int { return o.DimN }

func (o *OpenAI) Embed(ctx context.Context, texts []string) ([][]float32, error) {
	if o.BaseURL == "" || o.Model == "" {
		return nil, ErrNotConfigured
	}
	body, _ := json.Marshal(map[string]any{"model": o.Model, "input": texts})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(o.BaseURL, "/")+"/embeddings", bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	if o.APIKey != "" {
		req.Header.Set("Authorization", "Bearer "+o.APIKey)
	}
	client := o.HTTP
	if client == nil {
		client = &http.Client{Timeout: 30 * time.Second}
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if resp.StatusCode >= 300 {
		return nil, fmt.Errorf("embed: http %d %s", resp.StatusCode, truncate(string(raw), 200))
	}
	var out struct {
		Data []struct {
			Embedding []float32 `json:"embedding"`
		} `json:"data"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, err
	}
	if len(out.Data) != len(texts) {
		return nil, fmt.Errorf("embed: 返回 %d 条，期望 %d 条", len(out.Data), len(texts))
	}
	vecs := make([][]float32, len(out.Data))
	for i, d := range out.Data {
		if o.DimN > 0 && len(d.Embedding) != o.DimN {
			return nil, fmt.Errorf("embed: 维度 %d 与 schema 的 vector(%d) 不一致", len(d.Embedding), o.DimN)
		}
		vecs[i] = d.Embedding
	}
	return vecs, nil
}

func truncate(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n]) + "…"
}
