// Package archtest 是微服务边界的唯一自动化守卫（契约 §0 / 方案 §3.1）。

// 规则违反即失败；规则本身由 TestRules_Negative 反向锁死，防止守卫悄悄失效。

package archtest

import (
	"go/parser"

	"go/token"

	"io/fs"

	"path/filepath"

	"strings"

	"testing"
)

const module = "staffbot"

// roots 是受守卫的代码根。e2e 是测试夹具，允许直接 import 服务包。

var roots = []string{"../../contracts", "../../kit", "../../services"}

func TestImportBoundaries(t *testing.T) {

	scanned := 0

	for _, root := range roots {

		walk(t, root, func(rel string, imports []string) {

			scanned++

			for _, imp := range imports {

				if msg := Violation(rel, imp); msg != "" {

					t.Error(msg)

				}

			}

		})

	}

	if scanned == 0 {

		t.Fatal("一个 Go 文件都没扫到，守卫形同虚设（路径写法变了？）")

	}

}

// Violation 返回空串表示合法。纯函数，供正向扫描与负向用例共用。

func Violation(rel, imp string) string {

	// 1. kit/ 是纯技术底座：不知晓业务，也不依赖契约生成物。

	if strings.HasPrefix(rel, "kit/") {

		if strings.HasPrefix(imp, module+"/services/") {

			return rel + ": kit 不许依赖服务 " + imp

		}

		if strings.HasPrefix(imp, module+"/contracts/") {

			return rel + ": kit 不许依赖契约层 " + imp

		}

	}

	// 2. contracts/ 是契约：不许依赖任何实现。

	if strings.HasPrefix(rel, "contracts/") {

		if strings.HasPrefix(imp, module+"/services/") || strings.HasPrefix(imp, module+"/kit/") {

			return rel + ": contracts 不许依赖实现 " + imp

		}

	}

	// 3. 服务之间零源码耦合：只能走 gRPC / RocketMQ。

	if svc, own := serviceOf(rel); svc != "" {

		if other, isSvc := serviceOfImport(imp); isSvc && other != svc {

			return rel + ": 服务 " + svc + " 不许 import 服务 " + other

		}

		_ = own

		// 3b. app 不许直接 import 本服务的 adapters（只能经 ports 抽象）：

		// 否则「换掉 Docker/pg 实现」会变成改业务代码。既有例外见 appAdaptersExempt。

		// _test.go 允许直连 adapters：测试要装配真实现，且不随二进制发布。
		if strings.Contains(rel, "/app/") && !strings.HasSuffix(rel, "_test.go") &&
			sameServiceAdapters(rel, imp) && !appAdaptersExempt[rel] {

			return rel + ": app 不许直接依赖 adapters（请走 ports） " + imp

		}

		// 4. domain 只放纯业务类型：不许碰驱动与网络栈；app 也不许渗透 Gin。

		if strings.Contains(rel, "/domain/") && isInfra(imp) {

			return rel + ": domain 不许依赖基础设施 " + imp

		}

		if strings.Contains(rel, "/app/") && strings.HasPrefix(imp, "github.com/gin-gonic/gin") {

			return rel + ": app 不许依赖 Web 框架 " + imp

		}

	}

	return ""

}

func serviceOf(rel string) (svc string, ok bool) {

	rest, found := strings.CutPrefix(rel, "services/")

	if !found {

		return "", false

	}

	svc, _, _ = strings.Cut(rest, "/")

	return svc, true

}

// appAdaptersExempt 是**已存在**的例外清单（不是允许新代码这么写）。
//
// 空表是目标状态：飞书链路已收敛到 ports.DocFetcher，app 不再直连 adapters。
// 新增条目必须在 PR 描述里说明为什么不能走 ports。

var appAdaptersExempt = map[string]bool{}

// sameServiceAdapters 判断 imp 是否指向 rel 所属服务的 adapters 子包。

func sameServiceAdapters(rel, imp string) bool {

	svc, ok := serviceOf(rel)

	if !ok {

		return false

	}

	return strings.HasPrefix(imp, module+"/services/"+svc+"/adapters/")

}

func serviceOfImport(imp string) (string, bool) {

	rest, found := strings.CutPrefix(imp, module+"/services/")

	if !found {

		return "", false

	}

	svc, _, _ := strings.Cut(rest, "/")

	return svc, true

}

// isInfra 是 domain 层的禁用依赖清单（AGENTS §5.3）。

func isInfra(imp string) bool {

	for _, banned := range []string{

		"github.com/jackc/pgx", "github.com/redis", "google.golang.org/grpc",

		"github.com/gin-gonic/gin", "net/http", "database/sql",

		"github.com/apache/rocketmq", "github.com/hashicorp/consul", module + "/kit/",
	} {

		if strings.HasPrefix(imp, banned) {

			return true

		}

	}

	return false

}

func TestRules_Negative(t *testing.T) {

	cases := []struct {
		name, rel, imp string

		wantViolation bool
	}{

		{"kit 反向依赖服务", "kit/bootstrap/bootstrap.go", module + "/services/runtime", true},

		{"kit 反向依赖契约", "kit/mq/mq.go", module + "/contracts/gen/go/staffbot/common/v1", true},

		{"contracts 依赖实现", "contracts/dsl/runner.go", module + "/services/runtime", true},

		{"contracts 依赖 kit", "contracts/dsl/dsl.go", module + "/kit/idgen", true},

		{"服务互引", "services/im-gateway/app/service.go", module + "/services/control-plane", true},

		{"服务内引本服务", "services/runtime/app/service.go", module + "/services/runtime/ports", false},

		{"服务引 kit", "services/runtime/app/service.go", module + "/kit/mq", false},

		{"服务引契约", "services/runtime/app/service.go", module + "/contracts/dsl", false},

		{"domain 引 pgx", "services/control-plane/domain/types.go", "github.com/jackc/pgx/v5", true},

		{"domain 引 net/http", "services/im-gateway/domain/types.go", "net/http", true},

		{"domain 引 gin", "services/control-plane/domain/types.go", "github.com/gin-gonic/gin", true},

		{"app 引 gin", "services/control-plane/app/service.go", "github.com/gin-gonic/gin", true},

		{"app 引本服务 adapters", "services/capability-hub/app/service.go", module + "/services/capability-hub/adapters/docker", true},

		{"app 引他服务 adapters", "services/runtime/app/agent.go", module + "/services/control-plane/adapters/pg", true},

		{"app 引飞书适配器被拦（已无豁免）", "services/control-plane/app/knowledge.go", module + "/services/control-plane/adapters/feishu", true},
		{"app 的既有例外仍放行", "services/runtime/app/agent_test.go", module + "/services/runtime/adapters/cpclient", false},
		{"app 测试文件可直连 adapters", "services/capability-hub/app/integration_test.go", module + "/services/capability-hub/adapters/docker", false},

		{"transport 引 adapters 合法", "services/capability-hub/transport/grpc/server.go", module + "/services/capability-hub/adapters/docker", false},

		{"transport 引 gin", "services/control-plane/transport/http/handlers.go", "github.com/gin-gonic/gin", false},

		{"domain 纯 stdlib", "services/im-gateway/domain/types.go", "errors", false},

		{"kit 内部互引", "kit/bootstrap/bootstrap.go", module + "/kit/config", false},
	}

	for _, c := range cases {

		t.Run(c.name, func(t *testing.T) {

			got := Violation(c.rel, c.imp)

			if (got != "") != c.wantViolation {

				t.Fatalf("Violation(%s, %s) = %q, want violation=%v", c.rel, c.imp, got, c.wantViolation)

			}

		})

	}

}

// normalizeRel 把 ".../../services/x" 归一化成 "services/x"。
// 这里踩过一次真坑：原来的 TrimPrefix(path,"../") 只吃一层，walk 出来的 rel 仍带碰上前缀，
// 于是所有以 "kit/"/"contracts/"/"services/" 开头的规则**在真实扫描里全部不命中**，
// 守卫看起来全绿、实际空转（负向用例直接喂 "services/..." 所以一直是绿的）。
func normalizeRel(path string) string {
	path = strings.TrimPrefix(path, "./")
	for strings.HasPrefix(path, "../") {
		path = path[3:]
	}
	return strings.TrimPrefix(path, "/")
}

func walk(t *testing.T, root string, fn func(rel string, imports []string)) {

	t.Helper()

	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {

		if err != nil {

			return err

		}

		if d.IsDir() || !strings.HasSuffix(path, ".go") {

			return nil

		}

		f, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.ImportsOnly)

		if err != nil {

			return err

		}

		imports := make([]string, 0, len(f.Imports))

		for _, spec := range f.Imports {

			imports = append(imports, strings.Trim(spec.Path.Value, `"`))

		}

		fn(normalizeRel(filepath.ToSlash(path)), imports)

		return nil

	})

	if err != nil {

		t.Fatal(err)

	}

}
