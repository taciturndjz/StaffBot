package runtimesvc

import (
	"fmt"

	"staffbot/kit/config"
)

// Config 是 runtime 独占的配置 schema。
type Config struct {
	config.Base `yaml:",inline"`

	Tenant   string          `yaml:"tenant"`
	Postgres config.Postgres `yaml:"postgres"`
	Redis    config.Redis    `yaml:"redis"`
	MQ       config.MQ       `yaml:"mq"`

	Model struct {
		DefaultRoute string `yaml:"default_route"`
	} `yaml:"model"`

	Peers struct {
		ControlPlane string `yaml:"control_plane_grpc"`
		// CapabilityHub 为空表示沙箱未部署：fs.*/shell.exec 不暴露给模型（不假装可用）。
		CapabilityHub string `yaml:"capability_hub_grpc"`
	} `yaml:"peers"`

	// InternalSecret 是服务间共享密钥：只有持它的调用方（control-plane）才能提交 console_draft 试跑。
	InternalSecret string `yaml:"internal_secret"`
}

// LoadConfig 默认值 → YAML → 环境变量 → 密钥解析 → fail-fast 校验。
func LoadConfig() (*Config, error) {
	c := &Config{}
	c.Env = "dev"
	c.HTTPPort, c.GRPCPort = 8083, 9083
	c.Tenant = "01930000-0000-7000-8000-000000000001"
	c.MQ.Group, c.MQ.Topic, c.MQ.Retry = "runtime-producer", "sb-run-events", 3
	c.Model.DefaultRoute = "route:default-chat"
	c.Peers.ControlPlane = "127.0.0.1:9082"
	c.Peers.CapabilityHub = ""
	c.InternalSecret = "dev://staffbot-internal-0123456789"

	if err := config.Load(config.Path("services/runtime/config.yaml"), c); err != nil {
		return nil, err
	}
	c.Base.FromEnv()
	config.Str(&c.Tenant, "SB_TENANT")
	config.Str(&c.Postgres.DSN, "SB_POSTGRES_DSN")
	config.Str(&c.Redis.Addr, "SB_REDIS_ADDR")
	config.Str(&c.Model.DefaultRoute, "SB_MODEL_DEFAULT_ROUTE")
	config.Str(&c.Peers.ControlPlane, "SB_CP_GRPC")
	config.Str(&c.Peers.CapabilityHub, "SB_CAP_GRPC")
	config.Str(&c.InternalSecret, "SB_INTERNAL_SECRET")
	config.Str(&c.MQ.Group, "SB_MQ_GROUP")
	config.Int(&c.MQ.Retry, "SB_MQ_RETRY")
	if err := config.ResolveAll(&c.Postgres.DSN, &c.InternalSecret); err != nil {
		return nil, err
	}
	return c, c.validate()
}

func (c *Config) validate() error {
	if c.Postgres.DSN == "" {
		return fmt.Errorf("config missing required: postgres.dsn")
	}
	return nil
}
