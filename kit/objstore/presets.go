package objstore

import "strings"

// Preset 是一个「厂商形态」的静态描述：管理员页面据此渲染表单、校验与置灰。
//
// 设计取舍：厂商差异**全部是数据**，代码只有一套 SigV4。新增一个 S3 兼容厂商
// 只需要在下面的表里加一行，不需要动 Store 实现。
type Preset struct {
	ID    string `json:"id"`
	Label string `json:"label"`
	Note  string `json:"note,omitempty"`
	// EndpointTemplate 用 <region>/<account> 占位；空表示由管理员手填。
	EndpointTemplate string   `json:"endpoint_template,omitempty"`
	Regions          []string `json:"regions,omitempty"`
	DefaultPathStyle bool     `json:"default_path_style"`
	// Signature 目前只有 sigv4；oss4 表示「协议不同，未实现」。
	Signature string `json:"signature"`
	// Available=false 时管理页必须置灰并展示 DisabledReason（禁止假装可用）。
	Available      bool   `json:"available"`
	DisabledReason string `json:"disabled_reason,omitempty"`
}

// presets 是厂商目录（顺序 = 管理页展示顺序）。
//
// 兼容性是按协议判断的，不是按宣传判断：S3 兼容 = 能签名 SigV4 且实现
// PutObject/GetObject/DeleteObject/HeadObject。阿里云 OSS 用 OSS4-HMAC-SHA256，
// canonical request 与 AWS SigV4 不同，直连只会 403，因此置灰。
var presets = []Preset{
	{ID: "local", Label: "本机磁盘", Note: "单实例 / 小企业零依赖；副本数 >1 时必须换 S3",
		Signature: "", Available: true, DefaultPathStyle: false},
	{ID: "minio", Label: "MinIO（自托管）", Note: "内网自建，离线联调首选",
		EndpointTemplate: "http://<host>:9000", DefaultPathStyle: true, Signature: "sigv4", Available: true},
	{ID: "aws-s3", Label: "AWS S3", EndpointTemplate: "https://s3.<region>.amazonaws.com",
		Regions:   []string{"us-east-1", "us-west-2", "ap-southeast-1", "ap-northeast-1", "eu-west-1"},
		Signature: "sigv4", Available: true},
	{ID: "cloudflare-r2", Label: "Cloudflare R2", Note: "官方 S3 兼容；出网免费，最适合联调",
		EndpointTemplate: "https://<account>.r2.cloudflarestorage.com",
		Regions:          []string{"auto"}, Signature: "sigv4", Available: true},
	{ID: "backblaze-b2", Label: "Backblaze B2", EndpointTemplate: "https://s3.<region>.backblazeb2.com",
		Signature: "sigv4", Available: true},
	{ID: "qiniu-kodo", Label: "七牛云 Kodo", EndpointTemplate: "https://s3-<region>.qiniucs.com",
		Signature: "sigv4", Available: true, Note: "S3 协议兼容，首次接入请先「测试连接」"},
	{ID: "tencent-cos", Label: "腾讯云 COS", EndpointTemplate: "https://cos.<region>.myqcloud.com",
		Signature: "sigv4", Available: true, Note: "S3 接口兼容，首次接入请先「测试连接」"},
	{ID: "huawei-obs", Label: "华为云 OBS", EndpointTemplate: "https://obs.<region>.myhuaweicloud.com",
		Signature: "sigv4", Available: true, Note: "S3 协议兼容，首次接入请先「测试连接」"},
	{ID: "generic-s3", Label: "其它 S3 兼容服务", Note: "兜底：任何没列出的 S3 兼容存储",
		Signature: "sigv4", Available: true},
	{ID: "aliyun-oss", Label: "阿里云 OSS", EndpointTemplate: "https://oss-<region>.aliyuncs.com",
		Signature: "oss4", Available: false,
		DisabledReason: "OSS 用 OSS4-HMAC-SHA256 签名，与本服务的 SigV4 不兼容（直连会 403）；需要时用 generic-s3 指向兼容端点，或另加 OSS4 适配器"},
}

// Presets 返回厂商目录副本（调用方不该修改全局表）。
func Presets() []Preset {
	out := make([]Preset, len(presets))
	copy(out, presets)
	return out
}

// PresetByID 查厂商；unknown 返回 false（调用方据此 422，不猜默认值）。
func PresetByID(id string) (Preset, bool) {
	id = strings.ToLower(strings.TrimSpace(id))
	for _, p := range presets {
		if p.ID == id {
			return p, true
		}
	}
	return Preset{}, false
}
