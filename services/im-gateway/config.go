package imgateway

import (
	"fmt"
	"strings"

	"staffbot/kit/config"
)

// Config 是 im-gateway 独占的配置 schema（KnownFields 严格：写进本文件的字段必须被本服务读取）。
type Config struct {
	config.Base `yaml:",inline"`

	Tenant   string          `yaml:"tenant"`
	Postgres config.Postgres `yaml:"postgres"`
	Redis    config.Redis    `yaml:"redis"`
	Crypto   config.Crypto   `yaml:"crypto"`
	Auth     config.Auth     `yaml:"auth"`
	MQ       config.MQ       `yaml:"mq"`

	// InternalSecret 保护 /im/v1/notify（与 control-plane 共享）。
	InternalSecret string `yaml:"internal_secret"`

	Peers struct {
		ControlPlane string `yaml:"control_plane_grpc"`
		Runtime      string `yaml:"runtime_grpc"`
		BaseURL      string `yaml:"im_gateway_base_url"`
	} `yaml:"peers"`
}

// LoadConfig 默认值 → YAML → 环境变量 → 密钥解析 → fail-fast 校验。
func LoadConfig() (*Config, error) {
	c := &Config{}
	c.Env = "dev"
	c.HTTPPort, c.GRPCPort = 8081, 9081
	c.Tenant = "01930000-0000-7000-8000-000000000001"
	c.Auth.TokenTTL = 3600
	c.MQ.Group, c.MQ.Topic, c.MQ.Retry = "im-gateway-deliver", "sb-run-events", 3
	c.Peers.ControlPlane = "127.0.0.1:9082"
	c.Peers.Runtime = "127.0.0.1:9083"
	c.Peers.BaseURL = "http://127.0.0.1:8081"

	if err := config.Load(config.Path("services/im-gateway/config.yaml"), c); err != nil {
		return nil, err
	}
	c.Base.FromEnv()
	config.Str(&c.InternalSecret, "SB_INTERNAL_SECRET")
	config.Str(&c.Tenant, "SB_TENANT")
	config.Str(&c.Postgres.DSN, "SB_POSTGRES_DSN")
	config.Str(&c.Redis.Addr, "SB_REDIS_ADDR")
	config.Str(&c.Crypto.Key, "SB_CRYPTO_KEY")
	config.Str(&c.Auth.JWTSecret, "SB_AUTH_JWT_SECRET")
	config.Str(&c.Peers.ControlPlane, "SB_CP_GRPC")
	config.Str(&c.Peers.Runtime, "SB_RT_GRPC")
	config.Str(&c.Peers.BaseURL, "SB_IM_BASE_URL")
	config.Str(&c.MQ.Group, "SB_MQ_GROUP")
	config.Int(&c.MQ.Retry, "SB_MQ_RETRY")
	if err := config.ResolveAll(&c.Postgres.DSN, &c.Auth.JWTSecret, &c.Crypto.Key, &c.InternalSecret); err != nil {
		return nil, err
	}
	return c, c.validate()
}

func (c *Config) validate() error {
	var missing []string
	if c.Postgres.DSN == "" {
		missing = append(missing, "postgres.dsn")
	}
	if c.Crypto.Key == "" {
		missing = append(missing, "crypto.key")
	}
	if len(c.Auth.JWTSecret) < 16 {
		missing = append(missing, "auth.jwt_secret(>=16 chars)")
	}
	if len(missing) > 0 {
		return fmt.Errorf("config missing required: %s", strings.Join(missing, ", "))
	}
	if c.HTTPPort <= 0 || c.HTTPPort > 65535 {
		return fmt.Errorf("config http_port invalid: %d", c.HTTPPort)
	}
	return nil
}
