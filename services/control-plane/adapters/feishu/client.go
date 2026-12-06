// 飞书文档读取适配器：链接解析 → tenant_access_token（内存缓存）→ docx raw_content。
// 只做「读一篇文档」这一件事；鉴权失败一律返回错误给上层映射成 SB-CP-101x（fail-closed）。
package feishu

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"staffbot/services/control-plane/domain"
	"staffbot/services/control-plane/ports"
)

// Client 是最小飞书开放平台客户端。
type Client struct {
	AppID     string
	AppSecret string
	BaseURL   string // 默认 https://open.feishu.cn
	HTTP      *http.Client

	mu       sync.Mutex
	token    string
	expireAt time.Time
}

func (c *Client) base() string {
	if c.BaseURL != "" {
		return strings.TrimRight(c.BaseURL, "/")
	}
	return "https://open.feishu.cn"
}

func (c *Client) http() *http.Client {
	if c.HTTP != nil {
		return c.HTTP
	}
	return &http.Client{Timeout: 10 * time.Second}
}

// Token 取 tenant_access_token，提前 5 分钟过期重取。
func (c *Client) Token(ctx context.Context) (string, error) {
	if c.AppID == "" || c.AppSecret == "" {
		return "", ports.ErrDocNoCredentials
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.token != "" && time.Now().Before(c.expireAt) {
		return c.token, nil
	}
	body, _ := json.Marshal(map[string]string{"app_id": c.AppID, "app_secret": c.AppSecret})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.base()+"/open-apis/auth/v3/tenant_access_token/internal", strings.NewReader(string(body)))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.http().Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	var out struct {
		Code              int    `json:"code"`
		Msg               string `json:"msg"`
		TenantAccessToken string `json:"tenant_access_token"`
		Expire            int    `json:"expire"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return "", fmt.Errorf("飞书返回非 JSON（http %d）", resp.StatusCode)
	}
	if out.Code != 0 || out.TenantAccessToken == "" {
		return "", fmt.Errorf("飞书鉴权失败 code=%d msg=%s", out.Code, out.Msg)
	}
	ttl := time.Duration(out.Expire) * time.Second
	if ttl <= 0 {
		ttl = 30 * time.Minute
	}
	c.token, c.expireAt = out.TenantAccessToken, time.Now().Add(ttl-5*time.Minute)
	return c.token, nil
}

// Fetch 拉取一篇文档的纯文本正文。wiki 链接先换 obj_token 再读 docx 正文。
func (c *Client) Fetch(ctx context.Context, rawLink string) (*ports.Doc, error) {
	kind, token, err := domain.ParseFeishuLink(rawLink)
	if err != nil {
		return nil, err
	}
	tok, err := c.Token(ctx)
	if err != nil {
		return nil, err
	}
	if kind == "wiki" {
		obj, objKind, err := c.wikiNode(ctx, tok, token)
		if err != nil {
			return nil, err
		}
		token, kind = obj, objKind
	}
	if kind != "docx" {
		return nil, fmt.Errorf("暂不支持该文档类型: %s", kind)
	}
	content, err := c.rawContent(ctx, tok, token)
	if err != nil {
		return nil, err
	}
	return &ports.Doc{Token: token, Kind: kind, Title: c.docTitle(ctx, tok, token), Content: content, Revision: ""}, nil
}

func (c *Client) wikiNode(ctx context.Context, tok, nodeToken string) (objToken, objType string, err error) {
	var out struct {
		Code int    `json:"code"`
		Msg  string `json:"msg"`
		Data struct {
			Node struct {
				ObjToken string `json:"obj_token"`
				ObjType  string `json:"obj_type"`
			} `json:"node"`
		} `json:"data"`
	}
	if err := c.getJSON(ctx, tok, "/open-apis/wiki/v2/spaces/get_node?token="+url.QueryEscape(nodeToken), &out); err != nil {
		return "", "", err
	}
	if out.Code != 0 {
		return "", "", fmt.Errorf("飞书 wiki 节点读取失败 code=%d msg=%s", out.Code, out.Msg)
	}
	if out.Data.Node.ObjToken == "" {
		return "", "", errors.New("飞书 wiki 节点不存在或应用无权访问")
	}
	return out.Data.Node.ObjToken, out.Data.Node.ObjType, nil
}

func (c *Client) rawContent(ctx context.Context, tok, docToken string) (string, error) {
	var out struct {
		Code int    `json:"code"`
		Msg  string `json:"msg"`
		Data struct {
			Content string `json:"content"`
		} `json:"data"`
	}
	if err := c.getJSON(ctx, tok, "/open-apis/docx/v1/documents/"+url.PathEscape(docToken)+"/raw_content", &out); err != nil {
		return "", err
	}
	if out.Code != 0 {
		if out.Code == 1770001 || out.Code == 131006 || out.Code == 131021 {
			return "", ports.ErrDocForbidden
		}
		return "", fmt.Errorf("飞书文档读取失败 code=%d msg=%s", out.Code, out.Msg)
	}
	return strings.TrimSpace(out.Data.Content), nil
}

func (c *Client) docTitle(ctx context.Context, tok, docToken string) string {
	var out struct {
		Code int `json:"code"`
		Data struct {
			Document struct {
				Title string `json:"title"`
			} `json:"document"`
		} `json:"data"`
	}
	if err := c.getJSON(ctx, tok, "/open-apis/docx/v1/documents/"+url.PathEscape(docToken), &out); err != nil {
		return ""
	}
	return out.Data.Document.Title
}

func (c *Client) getJSON(ctx context.Context, tok, path string, into any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.base()+path, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+tok)
	resp, err := c.http().Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if resp.StatusCode == http.StatusForbidden {
		return ports.ErrDocForbidden
	}
	if resp.StatusCode >= 300 {
		return fmt.Errorf("飞书 http %d", resp.StatusCode)
	}
	return json.Unmarshal(raw, into)
}
