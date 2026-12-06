package triggersvc

import (
	"fmt"

	"staffbot/kit/config"
)

// Config 是 trigger-svc 独占的配置 schema。
type Config struct {
	config.Base `yaml:",inline"`

	Postgres config.Postgres `yaml:"postgres"`
	Peers    struct {
		Runtime string `yaml:"runtime_grpc"`
	} `yaml:"peers"`
	// Internal 是控制面调用本服务的共享密钥。
	Internal string `yaml:"internal_secret"`
	Enabled  bool   `yaml:"scheduler_enabled"`

	// 错过补偿与重试退避（见 designs Phase2 im-notify-schedule §5）。
	Scheduler struct {
		MaxCatchup   int `yaml:"max_catchup"`    // 单 tick 最多补跑几次，默认 1
		MaxRetries   int `yaml:"max_retries"`    // 失败最多重试几次，默认 3
		RetryBaseSec int `yaml:"retry_base_sec"` // 退避基数，默认 60
		RetryCapSec  int `yaml:"retry_cap_sec"`  // 退避上限，默认 1800
	} `yaml:"scheduler"`
}

// LoadConfig 默认值 → YAML → 环境变量。
func LoadConfig() (*Config, error) {
	c := &Config{}
	c.Env = "dev"
	c.HTTPPort, c.GRPCPort = 8085, 9085
	c.Enabled = true
	c.Scheduler.MaxCatchup = 1
	c.Scheduler.MaxRetries = 3
	c.Scheduler.RetryBaseSec = 60
	c.Scheduler.RetryCapSec = 1800
	if err := config.Load(config.Path("services/trigger-svc/config.yaml"), c); err != nil {
		return nil, err
	}
	c.Base.FromEnv()
	if err := config.ResolveAll(&c.Postgres.DSN, &c.Internal); err != nil {
		return nil, err
	}
	config.Str(&c.Postgres.DSN, "SB_POSTGRES_DSN")
	config.Str(&c.Peers.Runtime, "SB_RT_GRPC")
	config.Str(&c.Internal, "SB_INTERNAL_SECRET")
	config.Bool(&c.Enabled, "SB_SCHEDULER_ENABLED")
	config.Int(&c.Scheduler.MaxCatchup, "SB_SCHEDULER_MAX_CATCHUP")
	config.Int(&c.Scheduler.MaxRetries, "SB_SCHEDULER_MAX_RETRIES")
	config.Int(&c.Scheduler.RetryBaseSec, "SB_SCHEDULER_RETRY_BASE_SEC")
	config.Int(&c.Scheduler.RetryCapSec, "SB_SCHEDULER_RETRY_CAP_SEC")
	if c.HTTPPort <= 0 || c.HTTPPort > 65535 {
		return nil, fmt.Errorf("config http_port invalid: %d", c.HTTPPort)
	}
	return c, nil
}
