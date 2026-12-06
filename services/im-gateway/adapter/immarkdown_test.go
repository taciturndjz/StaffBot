package adapter

import "testing"

// IM 卡片（lark_md / actionCard）不支持标题/围栏/表格/分隔线，必须收敛成能渲染的子集。
func TestMarkdownForIM(t *testing.T) {
	cases := []struct{ in, want string }{
		{"# 角色\n你是测试 Agent。", "**角色**\n你是测试 Agent。"},
		{"### 工作准则\n- 结论先行", "**工作准则**\n- 结论先行"},
		{"```sh\nls -1\n```", "ls -1"},
		{"| 环境 | 入口 |\n|---|---|\n| 测试 | a |", "| 环境 | 入口 |\n| 测试 | a |"},
		{"> 引用一句", "引用一句"},
		{"上\n\n---\n\n下", "上\n\n下"},
		// 加粗/列表/链接本身就是 lark_md 支持的，必须原样保留
		{"**粗体** 与 `code`", "**粗体** 与 `code`"},
		{"", ""},
	}
	for _, c := range cases {
		if got := markdownForIM(c.in); got != c.want {
			t.Fatalf("in=%q\n got=%q\nwant=%q", c.in, got, c.want)
		}
	}
}
