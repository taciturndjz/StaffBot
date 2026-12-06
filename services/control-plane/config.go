package controlplane

import (
	"fmt"
	"strings"

	"staffbot/kit/config"
)

// Config 是 control-plane 独占的配置 schema。
type Config struct {
	config.Base `yaml:",inline"`

	Tenant   string          `yaml:"tenant"`
	Postgres config.Postgres `yaml:"postgres"`
	Auth     config.Auth     `yaml:"auth"`

	Model struct {
		BaseURL      string `yaml:"base_url"`
		APIKey       string `yaml:"api_key"`
		ModelName    string `yaml:"model_name"`
		DefaultRoute string `yaml:"default_route"`
		DryRun       bool   `yaml:"dry_run"`
	} `yaml:"model"`
	// Embed 是知识切片向量化（OpenAI 兼容 /embeddings）。留空则用本地哈希向量（离线可用）。
	Embed struct {
		BaseURL string `yaml:"base_url"`
		APIKey  string `yaml:"api_key"`
		Model   string `yaml:"model"`
		Dim     int    `yaml:"dim"`
	} `yaml:"embed"`

	// Objects 是对象存储（附件/产物/图标）。Dir 为空且 backend≠s3 = 附件功能不可用（接口 503，不假成功）。
	Objects config.Objects `yaml:"objects"`

	// Redis 是可选的跨副本基础设施（催办冷却等软状态）。空 = 各副本独立内存。
	Redis struct {
		Addr string `yaml:"addr"`
	} `yaml:"redis"`

	Peers struct {
		Runtime   string `yaml:"runtime_grpc"`
		IMGateway string `yaml:"im_gateway"`
		Trigger   string `yaml:"trigger_http"`
		// CapabilityHub 非空表示本部署接了沙箱：能力目录里的「沙箱文件」才会翻绿。
		CapabilityHub string `yaml:"capability_hub_grpc"`
		// EvalWorker 是强发布门禁的 Python sidecar（HTTP）。为空 = 门禁不可用 → 发布 fail-closed。
		EvalWorker string `yaml:"eval_worker_url"`
		// Obs 是观测聚合服务（内网 HTTP）。为空 = 面板 503（不假装有数据）。
		Obs string `yaml:"obs_url"`
	} `yaml:"peers"`

	// InternalSecret 是服务间共享密钥（im-gateway 通知 / trigger-svc 调度）。
	InternalSecret string `yaml:"internal_secret"`

	// Feishu 只用于读知识源文档（IM 收发仍在 im-gateway）。
	Feishu struct {
		AppID     string `yaml:"app_id"`
		AppSecret string `yaml:"app_secret"`
		BaseURL   string `yaml:"base_url"`
	} `yaml:"feishu"`
}

// LoadConfig 默认值 → YAML → 环境变量 → 密钥解析 → fail-fast 校验。
func LoadConfig() (*Config, error) {
	c := &Config{}
	c.Env = "dev"
	c.HTTPPort, c.GRPCPort = 8082, 9082
	c.Tenant = "01930000-0000-7000-8000-000000000001"
	c.Auth.TokenTTL = 3600
	c.Model.ModelName = "default"
	c.Model.DefaultRoute = "route:default-chat"
	c.Model.DryRun = true
	c.Objects.Backend = "local"
	c.Objects.Dir = "/var/lib/staffbot/objects"
	c.Peers.Runtime = "127.0.0.1:9083"
	c.Peers.IMGateway = "http://127.0.0.1:8081"
	c.InternalSecret = "dev://staffbot-internal-0123456789"

	if err := config.Load(config.Path("services/control-plane/config.yaml"), c); err != nil {
		return nil, err
	}
	c.Base.FromEnv()
	config.Str(&c.Tenant, "SB_TENANT")
	config.Str(&c.Postgres.DSN, "SB_POSTGRES_DSN")
	config.Str(&c.Auth.JWTSecret, "SB_AUTH_JWT_SECRET")
	config.Str(&c.Model.BaseURL, "SB_MODEL_BASE_URL")
	config.Str(&c.Model.APIKey, "SB_MODEL_API_KEY")
	config.Str(&c.Model.ModelName, "SB_MODEL_NAME")
	config.Str(&c.Model.DefaultRoute, "SB_MODEL_DEFAULT_ROUTE")
	config.Bool(&c.Model.DryRun, "SB_MODEL_DRY_RUN")
	config.Str(&c.Embed.BaseURL, "SB_EMBED_BASE_URL")
	config.Str(&c.Embed.APIKey, "SB_EMBED_API_KEY")
	config.Str(&c.Embed.Model, "SB_EMBED_MODEL")
	config.Int(&c.Embed.Dim, "SB_EMBED_DIM")
	config.Str(&c.Peers.Runtime, "SB_RT_GRPC")
	config.Str(&c.Peers.IMGateway, "SB_IM_GATEWAY")
	config.Str(&c.Peers.Trigger, "SB_TRIGGER_HTTP")
	config.Str(&c.Peers.CapabilityHub, "SB_CAP_GRPC")
	config.Str(&c.Peers.EvalWorker, "SB_EVAL_WORKER_URL")
	config.Str(&c.Peers.Obs, "SB_OBS_URL")
	config.Str(&c.Redis.Addr, "SB_REDIS_ADDR")
	c.Objects.BindEnv()
	config.Str(&c.InternalSecret, "SB_INTERNAL_SECRET")
	config.Str(&c.Feishu.AppID, "SB_FEISHU_APP_ID")
	config.Str(&c.Feishu.AppSecret, "SB_FEISHU_APP_SECRET")
	config.Str(&c.Feishu.BaseURL, "SB_FEISHU_BASE_URL")
	if c.Embed.Dim == 0 {
		c.Embed.Dim = 384 // 与 cp.knowledge_chunk.embedding vector(384) 一致
	}
	if err := config.ResolveAll(&c.Postgres.DSN, &c.Auth.JWTSecret, &c.Model.APIKey, &c.Embed.APIKey, &c.InternalSecret); err != nil {
		return nil, err
	}
	if err := c.Objects.Resolve(); err != nil {
		return nil, err
	}
	return c, c.validate()
}

func (c *Config) validate() error {
	var missing []string
	if c.Postgres.DSN == "" {
		missing = append(missing, "postgres.dsn")
	}
	if len(c.Auth.JWTSecret) < 16 {
		missing = append(missing, "auth.jwt_secret(>=16 chars)")
	}
	if len(missing) > 0 {
		return fmt.Errorf("config missing required: %s", strings.Join(missing, ", "))
	}
	return nil
}
