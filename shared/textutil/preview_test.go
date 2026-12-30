package textutil

import (
	"strings"
	"testing"
	"time"
)

func TestStripMarkdownForPreview(t *testing.T) {
	tests := []struct {
		name string
		in   string
		want string
	}{
		{
			name: "empty and whitespace",
			in:   "   \n\t  ",
			want: "",
		},
		{
			name: "hidden protocol tags stripped before markdown",
			in:   "<fairy_status>正在检索资料</fairy_status> **好的**，我已经整理完成",
			want: "好的，我已经整理完成",
		},
		{
			name: "partial trailing hidden protocol tag",
			in:   "好的，马上处理<fairy_sta",
			want: "好的，马上处理",
		},
		{
			name: "preserves natural conversational openings",
			in:   "好的，我已经帮你整理好方案",
			want: "好的，我已经帮你整理好方案",
		},
		{
			name: "preserves business bracket prefixes",
			in:   "[图片]",
			want: "[图片]",
		},
		{
			name: "preserves document bracket prefix",
			in:   "[文档] spec.pdf",
			want: "[文档] spec.pdf",
		},
		{
			name: "preserves pending question bracket prefix",
			in:   "[待回答] 请确认是否执行部署",
			want: "[待回答] 请确认是否执行部署",
		},
		{
			name: "closed fenced code block with lang",
			in:   "```go\nfmt.Println(\"hi\")\n```",
			want: `fmt.Println("hi")`,
		},
		{
			name: "unclosed trailing fenced code block from truncation",
			in:   "示例代码：\n```python\ndef f(x):\n    return x",
			want: "示例代码： def f(x): return x",
		},
		{
			name: "truncated bare fence header at tail",
			in:   "请看下面代码\n```typescript",
			want: "请看下面代码",
		},
		{
			name: "flattened legacy fenced code preview",
			in:   "请看 ```go fmt.Println(\"hi\") ``` 结束",
			want: `请看 go fmt.Println("hi") 结束`,
		},
		{
			name: "flattened legacy truncated fence tail with ellipsis",
			in:   "请看示例代码 ```python...",
			want: "请看示例代码",
		},
		{
			name: "inline code complete and truncated",
			in:   "请运行 `go test ./...` 并检查 `config",
			want: "请运行 go test ./... 并检查 config",
		},
		{
			name: "images and links complete and truncated",
			in:   "查看 [官方文档](https://example.com/docs) ![示意图](https://a.png) 以及 [更多](https://example.com/trunc",
			want: "查看 官方文档 示意图 以及 更多",
		},
		{
			name: "image with empty alt removed",
			in:   "配图：![](https://example.com/banner.png) 完成",
			want: "配图： 完成",
		},
		{
			name: "headings blockquotes lists and task lists",
			in:   "## 总结\n> 注意事项\n- [x] 已完成\n- [ ] 待处理\n* 无序一\n+ 无序二\n1. 第一项\n2) 第二项",
			want: "总结 注意事项 已完成 待处理 无序一 无序二 第一项 第二项",
		},
		{
			name: "nested blockquote heading and task list",
			in:   "> ### 嵌套标题\n> - [x] 嵌套任务",
			want: "嵌套标题 嵌套任务",
		},
		{
			name: "bold italic strikethrough and truncated emphasis fragments",
			in:   "**重点** _提示_ ~~旧方案~~ *说明* __强调__ 尾部 **未闭合 __碎片 ~~残余",
			want: "重点 提示 旧方案 说明 强调 尾部 未闭合 碎片 残余",
		},
		{
			name: "preserves snake_case identifiers and underscores inside words",
			in:   "请检查 `foo_bar_baz`、allow_shell_exec、max_age_hours 与 file_write 配置",
			want: "请检查 foo_bar_baz、allow_shell_exec、max_age_hours 与 file_write 配置",
		},
		{
			name: "boundary italic wrapping snake_case preserves inner underscore",
			in:   "参数 _foo_bar_ 已更新",
			want: "参数 foo_bar 已更新",
		},
		{
			name: "preserves arithmetic multiplication with spaces",
			in:   "计算结果 2 * 3 = 6",
			want: "计算结果 2 * 3 = 6",
		},
		{
			name: "markdown table with separator row and pipes",
			in:   "| 名称 | 数值 |\n|---|---|\n| CPU | 2% |\n| 内存 | 512MB |",
			want: "名称 数值 CPU 2% 内存 512MB",
		},
		{
			name: "markdown table with alignment colons",
			in:   "| 指标 | 状态 |\n| :---: | ---: |\n| 延迟 | 12ms |",
			want: "指标 状态 延迟 12ms",
		},
		{
			name: "flattened legacy table preview",
			in:   "| 名称 | 数值 | |---|---| | CPU | 2% |",
			want: "名称 数值 CPU 2%",
		},
		{
			name: "horizontal rules removed",
			in:   "第一段\n---\n第二段\n***\n第三段\n___\n结束",
			want: "第一段 第二段 第三段 结束",
		},
		{
			name: "inline html br and formatting tags",
			in:   "第一行<br>第二行<br/>第三行<br />第四行<b>加粗</b><i>斜体</i>",
			want: "第一行 第二行 第三行 第四行加粗斜体",
		},
		{
			name: "html tags with valid attributes stripped",
			in:   `<a href="https://example.com">官方文档</a> <span class="badge">V2.20</span>`,
			want: "官方文档 V2.20",
		},
		{
			name: "preserves code comparisons and generic expressions",
			in:   "条件 a<b && c>d 返回 Vec<A>、Map<K, V>、Box<B> 与 Pin<P>",
			want: "条件 a<b && c>d 返回 Vec<A>、Map<K, V>、Box<B> 与 Pin<P>",
		},
		{
			name: "markdown links and images with balanced parens in url",
			in:   "参考 [Wiki](https://en.wikipedia.org/wiki/Go_(programming_language)) 与 ![图](https://cdn.example.com/fig_(1).png) 以及 [截断](https://en.wikipedia.org/wiki/Go_(programming_language)",
			want: "参考 Wiki 与 图 以及 截断",
		},
		{
			name: "short truncated hidden protocol tag and orphaned closing tail",
			in:   "好的<fai",
			want: "好的",
		},
		{
			name: "orphaned closing hidden protocol tag fragment at tail",
			in:   "好的</fairy_sta",
			want: "好的",
		},
		{
			name: "preserves normal less-than expressions",
			in:   "当 x < 10 且 a <",
			want: "当 x < 10 且 a <",
		},
		{
			name: "unpaired emphasis on one line does not suppress valid italic on next line",
			in:   "*a *b *c\n下一行 *斜体* 与 _强调_\n同行 *正常* 后接 *x *y",
			want: "*a *b *c 下一行 斜体 与 强调 同行 正常 后接 *x *y",
		},
		{
			name: "emoji and mixed CJK English",
			in:   "🚀 **V2.20 发布** — `StripMarkdownForPreview` 已上线 _🎉_",
			want: "🚀 V2.20 发布 — StripMarkdownForPreview 已上线 🎉",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := StripMarkdownForPreview(tc.in)
			if got != tc.want {
				t.Fatalf("StripMarkdownForPreview(%q)\n got: %q\nwant: %q", tc.in, got, tc.want)
			}
		})
	}
}

func TestStripMarkdownForPreview_LinearTimeLargeUnpairedEmphasis(t *testing.T) {
	cases := []struct {
		name  string
		token string
	}{
		{name: "100KB unpaired star italic", token: "*a "},
		{name: "100KB unpaired underscore italic", token: "_a "},
	}

	const repeats = 34000 // ~102 KB single line
	const maxDuration = 500 * time.Millisecond

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			in := strings.Repeat(tc.token, repeats)
			want := strings.TrimSpace(in)

			start := time.Now()
			got := StripMarkdownForPreview(in)
			elapsed := time.Since(start)
			t.Logf("%s (%d bytes): %v", tc.name, len(in), elapsed)

			if got != want {
				t.Fatalf("unexpected output length: got %d, want %d", len(got), len(want))
			}
			if elapsed >= maxDuration {
				t.Fatalf("%s took %v, expected < %v", tc.name, elapsed, maxDuration)
			}
		})
	}
}
