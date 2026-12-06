package config

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

type sample struct {
	Base     `yaml:",inline"`
	Postgres Postgres `yaml:"postgres"`
	Custom   string   `yaml:"custom"`
}

func TestLoad_StrictAndInline(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "c.yaml")
	os.WriteFile(p, []byte("env: test\nhttp_port: 9001\ncustom: x\npostgres:\n  dsn: dev://dsn\n"), 0o600)

	var c sample
	c.HTTPPort = 8080
	if err := Load(p, &c); err != nil {
		t.Fatal(err)
	}
	if c.Env != "test" || c.HTTPPort != 9001 || c.Custom != "x" || c.Postgres.DSN != "dev://dsn" {
		t.Fatalf("解析错误: %+v", c)
	}

	os.WriteFile(p, []byte("nope: 1\n"), 0o600)
	if err := Load(p, &c); err == nil {
		t.Fatal("未知字段必须报错（KnownFields 严格）")
	}
}

func TestLoad_MissingFileIsOK(t *testing.T) {
	var c sample
	if err := Load(filepath.Join(t.TempDir(), "absent.yaml"), &c); err != nil {
		t.Fatalf("缺失文件应视为纯环境变量部署: %v", err)
	}
}

func TestResolve(t *testing.T) {
	t.Setenv("SB_TEST_SECRET", "s3cr3t")
	if got, err := Resolve("dev://plain"); err != nil || got != "plain" {
		t.Fatalf("dev:// got %q err %v", got, err)
	}
	if got, err := Resolve("secret://SB_TEST_SECRET"); err != nil || got != "s3cr3t" {
		t.Fatalf("secret:// got %q err %v", got, err)
	}
	if _, err := Resolve("secret://SB_TEST_ABSENT"); err == nil {
		t.Fatal("缺失 secret 必须报错（fail-closed）")
	}
	if got, err := Resolve("literal"); err != nil || got != "literal" {
		t.Fatalf("普通值 got %q err %v", got, err)
	}
}

func TestBaseFromEnv(t *testing.T) {
	t.Setenv("SB_PORT", "18081")
	t.Setenv("SB_GRPC_PORT", "19081")
	var b Base
	b.FromEnv()
	if b.HTTPPort != 18081 || b.GRPCPort != 19081 {
		t.Fatalf("env 覆盖失败: %+v", b)
	}
}

// 对象存储配置：env 覆盖 + 字段映射到 objstore.Options 不许漂。
// 这条挡的是「配了 s3 却因为字段没接上而静默用本地盘」。
func TestObjectsBindEnvAndMap(t *testing.T) {
	t.Setenv("SB_OBJSTORE_BACKEND", "s3")
	t.Setenv("SB_OBJSTORE_DIR", "/tmp/objs")
	t.Setenv("SB_OBJSTORE_S3_ENDPOINT", "http://minio:9000")
	t.Setenv("SB_OBJSTORE_S3_BUCKET", "staffbot")
	t.Setenv("SB_OBJSTORE_S3_REGION", "cn-hangzhou")
	t.Setenv("SB_OBJSTORE_S3_ACCESS_KEY", "dev://ak")
	t.Setenv("SB_OBJSTORE_S3_SECRET_KEY", "secret://SB_TEST_OBJ_SK")
	t.Setenv("SB_TEST_OBJ_SK", "sk-from-env")
	t.Setenv("SB_OBJSTORE_S3_PATH_STYLE", "true")

	var o Objects
	o.BindEnv()
	if err := o.Resolve(); err != nil { // secret:// 只能从环境变量取，不能是占位符
		t.Fatalf("凭据引用解析失败: %v", err)
	}
	if !o.Enabled() {
		t.Fatal("backend=s3 必须算已配置")
	}
	opts := o.Objstore()
	if opts.Backend != "s3" || opts.S3.Endpoint != "http://minio:9000" ||
		opts.S3.Bucket != "staffbot" || opts.S3.Region != "cn-hangzhou" ||
		opts.S3.AccessKey != "ak" || opts.S3.SecretKey != "sk-from-env" || !opts.S3.PathStyle {
		t.Fatalf("字段映射不一致: %+v", opts)
	}
}

// 对象存储配置的 JSON 契约：cp 回给 cap 的响应就是这条结构，
// 字段名漂了会静默变成零值（cap 回落 env，行为对不上管理页）。
func TestObjectsJSONRoundTrip(t *testing.T) {
	o := Objects{Backend: "s3"}
	o.Dir = "/data/objs"
	o.S3.Endpoint, o.S3.Bucket, o.S3.Region = "http://minio:9000", "staffbot", "us-east-1"
	o.S3.AccessKey, o.S3.SecretKey, o.S3.PathStyle = "ak", "sk", true

	raw, err := json.Marshal(o)
	if err != nil {
		t.Fatal(err)
	}
	var back Objects
	if err := json.Unmarshal(raw, &back); err != nil {
		t.Fatal(err)
	}
	if back != o {
		t.Fatalf("JSON 往返丢字段: %+v != %+v", back, o)
	}
	// 与 objstore.Options 的一对逆映射
}
