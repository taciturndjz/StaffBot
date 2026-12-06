// Package jwt 是 HS256 的最小实现（stdlib），被 control-plane（签发/校验）与
// im-gateway（校验控制台 Token）共用；签名密钥来自各服务配置的 auth.jwt_secret。
package jwt

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"strings"
	"time"
)

// Signer 签发与校验 Token。
type Signer struct {
	Secret []byte
	TTL    time.Duration
}

// Claims 是 Token 的有效载荷：sub=成员 id，tid=租户，epoch=perm_epoch。
type Claims struct {
	Sub   string   `json:"sub"`
	Tid   string   `json:"tid"`
	Roles []string `json:"roles,omitempty"`
	Epoch int64    `json:"epoch"`
	Exp   int64    `json:"exp"`
}

// New 建签发器。
func New(secret []byte, ttl time.Duration) *Signer { return &Signer{Secret: secret, TTL: ttl} }

func b64(b []byte) string { return base64.RawURLEncoding.EncodeToString(b) }

// Sign 生成 HS256 Token。
func (j *Signer) Sign(c Claims) string {
	header := b64([]byte(`{"alg":"HS256","typ":"JWT"}`))
	if c.Exp == 0 {
		c.Exp = time.Now().Add(j.TTL).Unix()
	}
	payload, _ := json.Marshal(c)
	body := header + "." + b64(payload)
	mac := hmac.New(sha256.New, j.Secret)
	mac.Write([]byte(body))
	return body + "." + b64(mac.Sum(nil))
}

// Verify 校验签名与过期时间；任何失败都返回 error（fail-closed）。
func (j *Signer) Verify(token string) (*Claims, error) {
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return nil, errors.New("token 格式非法")
	}
	mac := hmac.New(sha256.New, j.Secret)
	mac.Write([]byte(parts[0] + "." + parts[1]))
	want := b64(mac.Sum(nil))
	if !hmac.Equal([]byte(want), []byte(parts[2])) {
		return nil, errors.New("签名不匹配")
	}
	raw, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return nil, err
	}
	var c Claims
	if err := json.Unmarshal(raw, &c); err != nil {
		return nil, err
	}
	if c.Exp > 0 && time.Now().Unix() > c.Exp {
		return nil, errors.New("token 已过期")
	}
	return &c, nil
}

// Bearer 去掉 "Bearer " 前缀。
func Bearer(h string) string { return strings.TrimPrefix(h, "Bearer ") }
