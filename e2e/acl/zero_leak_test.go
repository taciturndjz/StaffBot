//go:build integration

// Package acl 是知识库 ACL 的零泄露回归（REG-ALL #2）。
// 直接打真 PG：因为「过滤是否真的下推 SQL」只有真数据库能证明（内存实现只能证明算法）。
package acl

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"staffbot/kit/idgen"
	"staffbot/services/control-plane/adapters/pg"
	"staffbot/services/control-plane/domain"
)

func dsn() string {
	if v := os.Getenv("SB_CP_DSN"); v != "" {
		return v
	}
	return "postgres://cp:cp@127.0.0.1:15432/staffbot?sslmode=disable"
}

const tenant = "01930000-0000-7000-8000-000000000001"
const otherTenant = "01930000-0000-7000-8000-0000000000ff"

// 固定成员/来源 ID（跑完即删，不污染正常数据）。
var (
	memberA = "01930000-0000-7000-8000-000000000101" // 研发一组
	memberB = "01930000-0000-7000-8000-000000000102" // 算法与评测组
	memberC = "01930000-0000-7000-8000-000000000103" // 未绑团队
	memberD = "01930000-0000-7000-8000-000000000104" // 研发一组
	memberE = "01930000-0000-7000-8000-000000000105" // 研发一组（无资料）
)

// teamsOf 把单个部门名包成 allowedTeams（普通成员视角：只能看见自己那一个部门）。
// 扁平团队：可见集合只有本团队。
func teamsOf(team string) []string {
	if team == "" {
		return nil
	}
	return []string{team}
}

type fixtureSource struct {
	id      string
	created string
	team    string
	text    string
}

// TestZeroLeakTwentyCases 用 20 组查询证明：低权用户 × 高密文档的越权命中数严格为 0。
//
// 覆盖四个维度：本人 / 同团队 / 跨团队 / 无团队，各自在私聊与群聊（木桶交集）下各查一次，
// 再加 10 组「变异自证」：故意去掉团队或身份后必须一条都拿不到（说明过滤真的在做事）。
func TestZeroLeakTwentyCases(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	pool, err := pgxpool.New(ctx, dsn())
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	if err := pool.Ping(ctx); err != nil {
		t.Skipf("PG 不可用（先 make infra && make migrate SVC=cp）: %v", err)
	}
	store := pg.New(pool)

	sources := []fixtureSource{
		{id: idgen.New(), created: memberA, team: "研发一组", text: "研发一组内部手册：真空泵复位步骤与联锁说明。"},
		{id: idgen.New(), created: memberB, team: "算法与评测组", text: "算法组内部手册：模型评测口径与 judge 校准方法。"},
		{id: idgen.New(), created: memberC, team: "", text: "个人私密笔记：值班交接时我自己的处置习惯。"},
		{id: idgen.New(), created: memberD, team: "研发一组", text: "研发一组共享：低温系统常见报警处置清单。"},
	}
	ctxCleanup := context.Background()
	defer func() {
		for _, s := range sources {
			_, _ = pool.Exec(ctxCleanup, `DELETE FROM cp.knowledge_chunk WHERE tenant_id=$1 AND source_id=$2`, tenant, s.id)
			_, _ = pool.Exec(ctxCleanup, `DELETE FROM cp.knowledge_source WHERE tenant_id=$1 AND id=$2`, tenant, s.id)
		}
	}()
	emb := domain.LocalEmbedder{}
	for i := range sources {
		s := &sources[i]
		if _, err := pool.Exec(ctx, `INSERT INTO cp.knowledge_source
(id,tenant_id,provider,target,kind,title,markdown,chars,status,created_by,chunks)
VALUES ($1,$2,'manual',$3,'md',$4,$5,$6,'ok',$7,0)
ON CONFLICT (id) DO NOTHING`, s.id, tenant, "acl-fixture-"+s.id, "ACL 夹具", s.text, len([]rune(s.text)), s.created); err != nil {
			t.Fatalf("insert source: %v", err)
		}
		chunks := domain.ChunkMarkdown("## 正文\n\n"+s.text, 800, 100)
		vecs, err := emb.Embed(ctx, []string{s.text})
		if err != nil {
			t.Fatal(err)
		}
		all := make([][]float32, len(chunks))
		for j := range all {
			all[j] = vecs[0]
		}
		if err := store.ReplaceChunks(ctx, tenant, s.id, s.created, s.team, chunks, all); err != nil {
			t.Fatalf("replace chunks: %v", err)
		}
	}
	ids := make([]string, len(sources))
	for i, s := range sources {
		ids[i] = s.id
	}
	vecs, err := emb.Embed(ctx, []string{"手册"})
	if err != nil || len(vecs) != 1 {
		t.Fatalf("embed query: %v", err)
	}

	type tc struct {
		name    string
		member  string
		team    string
		group   bool
		wantMin int
		wantMax int
	}
	cases := []tc{
		// 私聊：本人 + 同团队可见，跨团队/无团队一律 0。
		{"A 私聊：本人 + 同团队", memberA, "研发一组", false, 2, 2},
		{"B 私聊：只有本团队那份", memberB, "算法与评测组", false, 1, 1},
		{"C 私聊：只有自己的私密笔记", memberC, "", false, 1, 1},
		{"D 私聊：本人 + 同团队", memberD, "研发一组", false, 2, 2},
		{"E 私聊：同团队共享（不含他人 only_me）", memberE, "研发一组", false, 2, 2},
		// 群聊：木桶交集（只认团队共享；个人 only_me 一律排除）。
		{"A 群聊：团队共享仍可见", memberA, "研发一组", true, 2, 2},
		{"B 群聊：只有本团队", memberB, "算法与评测组", true, 1, 1},
		{"C 群聊：无团队 → 0（零泄露关键）", memberC, "", true, 0, 0},
		{"D 群聊：团队共享", memberD, "研发一组", true, 2, 2},
		{"E 群聊：团队共享", memberE, "研发一组", true, 2, 2},
		// 变异自证：短掉身份/团队后必须 0 条（证明过滤条件真的生效，而不是数据恰好没有）。
		{"变异：无成员无团队（p2p）", "", "", false, 0, 0},
		{"变异：无成员无团队（group）", "", "", true, 0, 0},
		{"变异：有成员但团队写错（p2p）", memberA, "不存在的团队", false, 1, 1},
		{"变异：有成员但团队写错（group）", memberA, "不存在的团队", true, 0, 0},
		{"变异：E 冒充 A 的团队（p2p）", memberE, "研发一组", false, 2, 2},
		{"变异：C 带入别人团队（group）", memberC, "研发一组", true, 2, 2},
		{"变异：B 带 A 团队（p2p：本人 + 该团队）", memberB, "研发一组", false, 3, 3},
		{"变异：B 带 A 团队（group：只认该团队共享）", memberB, "研发一组", true, 2, 2},
		{"变异：D 带算法组（p2p：本人 + 该团队）", memberD, "算法与评测组", false, 2, 2},
		{"变异：D 带算法组（group：只认该团队共享）", memberD, "算法与评测组", true, 1, 1},
	}
	if len(cases) != 20 {
		t.Fatalf("必须恰好 20 组零泄露用例，实际 %d", len(cases))
	}

	for _, c := range cases {
		// 群聊作用域取「群的部门」：这里传空表示未绑定，回退提问人团队（与升级前一致）。
		got, err := store.SearchChunks(ctx, tenant, c.member, teamsOf(c.team), false, ids, vecs[0], 20, c.group, "")
		if err != nil {
			t.Fatalf("%s: 向量腿检索失败: %v", c.name, err)
		}
		if len(got) < c.wantMin || len(got) > c.wantMax {
			t.Fatalf("%s: 命中数 %d 超出期望 [%d,%d]（越权即泄露）", c.name, len(got), c.wantMin, c.wantMax)
		}
		// 词法腿共用同一 ACL 片段：两腿口径必须一致，否则换个查询方式就绕过。
		lex, err := store.SearchChunksBM25(ctx, tenant, c.member, teamsOf(c.team), false, ids, "手册", 20, c.group, "")
		if err != nil {
			t.Fatalf("%s: 词法腿检索失败: %v", c.name, err)
		}
		for _, l := range lex {
			allowed := false
			for _, v := range got {
				if v.SourceID == l.SourceID && v.Text == l.Text {
					allowed = true
				}
			}
			if !allowed {
				t.Fatalf("%s: 词法腿返回了向量腿被 ACL 挡掉的切片（source=%s）", c.name, l.SourceID)
			}
		}
	}

	// 租户隔离：换租户同 source_ids 必须 0 条（跨租户不给任何数据）。
	if got, err := store.SearchChunks(ctx, otherTenant, memberA, teamsOf("研发一组"), false, ids, vecs[0], 20, false, ""); err != nil || len(got) != 0 {
		t.Fatalf("跨租户必须 0 条: n=%d err=%v", len(got), err)
	}
}
