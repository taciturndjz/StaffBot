// Package config 是服务级配置加载器（契约 §11）：
// YAML（KnownFields 严格）→ 环境变量覆盖 → dev:// / secret:// 解析 → 服务自校验。
//
// 每个服务只声明自己需要的字段（services/<svc>/config.go），不再共享一份全量 Config——
// 这是"配置独立"的落点：im-gateway 的 yaml 里没有 model 段，runtime 的 yaml 里没有 crypto 段。
package config

import (
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"
)

// Base 是每个服务都有的运行时字段。
type Base struct {
	Env      string `yaml:"env"`
	HTTPPort int    `yaml:"http_port"`
	GRPCPort int    `yaml:"grpc_port"`
}

// Postgres / Redis / Auth / Crypto / MQ 是可复用的基础设施配置块。
type Postgres struct {
	DSN string `yaml:"dsn"`
}

type Redis struct {
	Addr string `yaml:"addr"`
}

type Auth struct {
	JWTSecret string `yaml:"jwt_secret"`
	TokenTTL  int    `yaml:"token_ttl_seconds"`
}

type Crypto struct {
	// Key 是渠道凭据信封加密（AES-256-GCM）主密钥材料。
	Key string `yaml:"key"`
}

// MQ 是事件总线参数；Redis Addr 为空表示不启用事件总线（单测/本地）。
type MQ struct {
	Group string `yaml:"group"`
	Topic string `yaml:"topic"`
	Retry int    `yaml:"retry"`
}

// FromEnv 覆盖所有服务共有的环境变量。
func (b *Base) FromEnv() {
	Str(&b.Env, "SB_ENV")
	Int(&b.HTTPPort, "SB_PORT")
	Int(&b.GRPCPort, "SB_GRPC_PORT")
}

// Load 读取 YAML；文件不存在表示纯环境变量部署（容器/K8s）。
func Load(path string, dst any) error {
	if path == "" {
		return nil
	}
	b, err := os.ReadFile(path)
	switch {
	case err == nil:
		dec := yaml.NewDecoder(strings.NewReader(string(b)))
		dec.KnownFields(true)
		if err := dec.Decode(dst); err != nil {
			return fmt.Errorf("config %s: %w", path, err)
		}
	case errors.Is(err, os.ErrNotExist):
		return nil
	default:
		return fmt.Errorf("config %s: %w", path, err)
	}
	return nil
}

// Resolve 支持 dev://<literal> 与 secret://<ENV_NAME>，禁止在 YAML 里硬编码真实密钥。
func Resolve(v string) (string, error) {
	switch {
	case strings.HasPrefix(v, "dev://"):
		return strings.TrimPrefix(v, "dev://"), nil
	case strings.HasPrefix(v, "secret://"):
		name := strings.TrimPrefix(v, "secret://")
		got := os.Getenv(name)
		if got == "" {
			return "", fmt.Errorf("config: secret://%s 引用的环境变量为空", name)
		}
		return got, nil
	}
	return v, nil
}

// ResolveAll 对一组字段就地解析。
func ResolveAll(fields ...*string) error {
	for _, f := range fields {
		v, err := Resolve(*f)
		if err != nil {
			return err
		}
		*f = v
	}
	return nil
}

// Str / Int / Bool 是环境变量覆盖。
func Str(dst *string, key string) {
	if v, ok := os.LookupEnv(key); ok {
		*dst = v
	}
}

func Int(dst *int, key string) {
	if v, ok := os.LookupEnv(key); ok {
		if n, err := strconv.Atoi(v); err == nil {
			*dst = n
		}
	}
}

func Bool(dst *bool, key string) {
	if v, ok := os.LookupEnv(key); ok {
		if b, err := strconv.ParseBool(v); err == nil {
			*dst = b
		}
	}
}

// Env 读取字符串环境变量（带默认值）。
func Env(key, def string) string {
	if v, ok := os.LookupEnv(key); ok {
		return v
	}
	return def
}

// Path 返回 SB_CONFIG 或调用方给的默认路径。
func Path(def string) string {
	if v := os.Getenv("SB_CONFIG"); v != "" {
		return v
	}
	return def
}
