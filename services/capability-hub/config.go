package caphub

import (
	"fmt"

	"staffbot/kit/config"
)

// Config 是 capability-hub 独占的配置 schema。
type Config struct {
	config.Base `yaml:",inline"`

	Tenant   string          `yaml:"tenant"`
	Postgres config.Postgres `yaml:"postgres"`
	// Objects 是对象存储（附件/产物/基线 manifest）。Enabled=false = 工作区文件功能不可用。
	Objects config.Objects `yaml:"objects"` // local | s3（s3 = SigV4 兼容，配不全启动即失败）

	// Crypto 是凭据信封加密主密钥（MCP bearer/服务账号凭据，与 cp.model_provider 同套）。
	Crypto config.Crypto `yaml:"crypto"`

	// InternalSecret 是内网服务间共享密钥；仅用于「仍是 dev 默认值 + 在用 S3」的启动告警。
	InternalSecret string `yaml:"internal_secret"`

	// Sandbox 是容器沙箱参数；隔离约束（断网/只读根/限额）在适配器里硬编码，不在这里开放。
	Sandbox struct {
		// DockerHost：unix:///var/run/docker.sock（容器内）或 tcp://127.0.0.1:2375（本机调试）。
		DockerHost string `yaml:"docker_host"`
		Image      string `yaml:"image"`
		// IdleTimeout 后停容器（命名卷保活）；Retention 后删容器 + 卷。
		IdleTimeout string `yaml:"idle_timeout"`
		Retention   string `yaml:"retention"`
		// Enabled=false 时沙箱工具整体不可用（能力目录据此翻红，禁止假成功）。
		Enabled bool `yaml:"enabled"`
	} `yaml:"sandbox"`
}

// LoadConfig 默认值 → YAML → 环境变量。
func LoadConfig() (*Config, error) {
	c := &Config{}
	c.Env = "dev"
	c.HTTPPort, c.GRPCPort = 8084, 9084
	c.Tenant = "01930000-0000-7000-8000-000000000001"
	c.Sandbox.DockerHost = "unix:///var/run/docker.sock"
	c.Sandbox.Image = "staffbot/sandbox:dev"
	c.Sandbox.IdleTimeout = "15m"
	c.Sandbox.Retention = "24h"
	c.Sandbox.Enabled = true
	c.Objects.Backend = "local"
	c.Objects.Dir = "/var/lib/staffbot/objects"
	if err := config.Load(config.Path("services/capability-hub/config.yaml"), c); err != nil {
		return nil, err
	}
	c.Base.FromEnv()
	config.Str(&c.Tenant, "SB_TENANT")
	config.Str(&c.Postgres.DSN, "SB_POSTGRES_DSN")
	config.Str(&c.Crypto.Key, "SB_CRYPTO_KEY")
	config.Str(&c.InternalSecret, "SB_INTERNAL_SECRET")
	c.Objects.BindEnv()
	config.Str(&c.Sandbox.DockerHost, "SB_DOCKER_HOST")
	config.Str(&c.Sandbox.Image, "SB_SANDBOX_IMAGE")
	config.Str(&c.Sandbox.IdleTimeout, "SB_SANDBOX_IDLE")
	config.Str(&c.Sandbox.Retention, "SB_SANDBOX_RETENTION")
	config.Bool(&c.Sandbox.Enabled, "SB_SANDBOX_ENABLED")
	if err := config.ResolveAll(&c.Postgres.DSN, &c.InternalSecret); err != nil {
		return nil, err
	}
	if err := c.Objects.Resolve(); err != nil {
		return nil, err
	}
	if c.HTTPPort <= 0 || c.HTTPPort > 65535 {
		return nil, fmt.Errorf("config http_port invalid: %d", c.HTTPPort)
	}
	return c, nil
}
