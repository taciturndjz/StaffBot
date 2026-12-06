package config

import "staffbot/kit/objstore"

// Objects 是对象存储配置（cp / capability-hub 共用同一套字段与 env 名）。
//
//   - local：单机/dev 用，写本地目录。多副本/多机不共享 → 生产必须 s3。
//   - s3：S3 兼容后端（AWS S3 / MinIO / 其它 SigV4 兼容口）。
//
// 阿里云 OSS 的签名不是 AWS SigV4，用这里的 endpoint 指过去会 403；
// 要接 OSS 得单独一个适配器（见 docs/plans/2026-11-27-*）。
//
// json tag 是跨服务契约（控制台/服务间配置互通），不是装饰。
type Objects struct {
	Backend string `yaml:"backend" json:"backend"`
	Dir     string `yaml:"dir" json:"dir"`
	S3      struct {
		Endpoint  string `yaml:"endpoint" json:"endpoint"` // http://minio:9000
		Bucket    string `yaml:"bucket" json:"bucket"`
		Region    string `yaml:"region" json:"region"` // 空 = us-east-1
		AccessKey string `yaml:"access_key" json:"access_key"`
		SecretKey string `yaml:"secret_key" json:"secret_key"`
		PathStyle bool   `yaml:"path_style" json:"path_style"` // MinIO 默认 true
	} `yaml:"s3" json:"s3"`
}

// BindEnv 读 SB_OBJSTORE_*（两个服务共用，避免各自抄一遍 env 名）。
func (o *Objects) BindEnv() {
	Str(&o.Backend, "SB_OBJSTORE_BACKEND")
	Str(&o.Dir, "SB_OBJSTORE_DIR")
	Str(&o.S3.Endpoint, "SB_OBJSTORE_S3_ENDPOINT")
	Str(&o.S3.Bucket, "SB_OBJSTORE_S3_BUCKET")
	Str(&o.S3.Region, "SB_OBJSTORE_S3_REGION")
	Str(&o.S3.AccessKey, "SB_OBJSTORE_S3_ACCESS_KEY")
	Str(&o.S3.SecretKey, "SB_OBJSTORE_S3_SECRET_KEY")
	Bool(&o.S3.PathStyle, "SB_OBJSTORE_S3_PATH_STYLE")
}

// Resolve 解析密钥引用（dev:// / secret://）。凭据只走 env 或密钥引用，不进 yaml。
func (o *Objects) Resolve() error {
	return ResolveAll(&o.S3.AccessKey, &o.S3.SecretKey)
}

// Objstore 转成 objstore.Options（字段映射只此一处，两个服务都走它）。
func (o Objects) Objstore() objstore.Options {
	return objstore.Options{Backend: o.Backend, Dir: o.Dir, S3: objstore.S3Config{
		Endpoint: o.S3.Endpoint, Bucket: o.S3.Bucket, Region: o.S3.Region,
		AccessKey: o.S3.AccessKey, SecretKey: o.S3.SecretKey, PathStyle: o.S3.PathStyle,
	}}
}

// Enabled 回答「有没有配对象存储」：s3 只要 backend 指定就算配（配错让启动失败，不吞）；
// local 必须有目录。
func (o Objects) Enabled() bool {
	if o.Backend == "s3" {
		return true
	}
	return o.Dir != ""
}

// DevInternalSecret 是 compose / config.yaml 里的开发默认内网密钥。
// 生产必须覆盖：它同时是「内网接口是否可信」的唯一凭据（伪造它就能读到对象存储 AK/SK）。
const DevInternalSecret = "staffbot-internal-0123456789"

// InternalSecretLooksDefault 回答「这个内网密钥还是开发默认值/空吗」（启动时 WARN 用）。
func InternalSecretLooksDefault(v string) bool {
	return v == "" || v == DevInternalSecret
}
