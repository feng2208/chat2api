package protocol

import "testing"

func assertCleanedReply(t *testing.T, input string, stripTags []string, want string) {
	t.Helper()
	got := CleanReplyText(input, stripTags)
	if got != want {
		t.Fatalf("CleanReplyText(%q, %#v) = %q, want %q", input, stripTags, got, want)
	}
}

func TestCleanReplyText(t *testing.T) {
	cases := []struct {
		name      string
		input     string
		stripTags []string
		want      string
	}{
		{
			name:  "default strips self-closing and paired Cite",
			input: `开头 <Cite id="1" ref="a/b"/> 正文 <Cite>需要删除的内容</Cite> 结尾。`,
			want:  "开头 正文 结尾。",
		},
		{
			name:  "Cite before punctuation drops trailing space",
			input: `结论在这里 <Cite xxxxxx/>。下一句 <Cite>ref</Cite>！`,
			want:  "结论在这里。下一句！",
		},
		{
			name:  "Cite with quotes containing gt and slash",
			input: `文本 <Cite note="a > b" url="https://a.com/x"/> 继续。`,
			want:  "文本 继续。",
		},
		{
			name:  "nested Cite tags",
			input: `前 <Cite>outer <Cite>inner</Cite> end</Cite> 后`,
			want:  "前 后",
		},
		{
			name:      "custom tags self-closing and paired case-insensitive",
			input:     `A <mytag xxx/> B <MyTag>隐藏</MYTAG> C`,
			stripTags: []string{"Cite", "mytag"},
			want:      "A B C",
		},
		{
			name:      "leading and trailing stripped tags trim boundary spaces",
			input:     `  <mytag>head</mytag>  hello world  <Cite id="9"/>  `,
			stripTags: []string{"Cite", "mytag"},
			want:      "hello world",
		},
		{
			name:  "Link self-closing converts to markdown",
			input: `<Link url="https://modelcontextprotocol.io/" title="Model Context Protocol（MCP）"/>`,
			want:  `[Model Context Protocol（MCP）](https://modelcontextprotocol.io/)`,
		},
		{
			name:  "Link with swapped attributes and single quotes and entities",
			input: `参考 <Link title='MCP &amp; Docs' url='https://modelcontextprotocol.io/docs?a=1&amp;b=2' />。`,
			want:  `参考 [MCP & Docs](https://modelcontextprotocol.io/docs?a=1&b=2)。`,
		},
		{
			name:  "Link paired form and fallback title",
			input: `见 <Link url="https://example.com/a">文档A</Link> 和 <Link url="https://example.com/b"/>`,
			want:  `见 [文档A](https://example.com/a) 和 [https://example.com/b](https://example.com/b)`,
		},
		{
			name:      "combined Cite and Link and custom tag",
			input:     "MCP 是开放协议 <Cite id=\"1\"/>。\n详情见 <Link url=\"https://modelcontextprotocol.io/\" title=\"Model Context Protocol（MCP）\"/> <mytag attr=\"1\"/>。",
			stripTags: []string{"Cite", "mytag"},
			want:      "MCP 是开放协议。\n详情见 [Model Context Protocol（MCP）](https://modelcontextprotocol.io/)。",
		},
		{
			name:      "explicit empty strip_tags disables Cite stripping but keeps Link conversion",
			input:     `保留 <Cite id="1"/>，转换 <Link url="https://example.com" title="Ex"/>`,
			stripTags: []string{},
			want:      `保留 <Cite id="1"/>，转换 [Ex](https://example.com)`,
		},
		{
			name:  "preserves unrelated tags math and markdown hard line breaks",
			input: "1 < 2 且 <Citation>保留</Citation> 且 <div>html</div>\nline1  \nline2",
			want:  "1 < 2 且 <Citation>保留</Citation> 且 <div>html</div>\nline1  \nline2",
		},
		{
			name:  "preserves html link without url or href",
			input: `<link rel="stylesheet" href="">文本`,
			want:  `<link rel="stylesheet" href="">文本`,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			assertCleanedReply(t, tc.input, tc.stripTags, tc.want)
		})
	}
}

func TestReplyCleanerStreamingMatchesFullClean(t *testing.T) {
	input := "第一句 <Cite id=\"1\"/>。参考 <Link url=\"https://modelcontextprotocol.io/\" title=\"Model Context Protocol（MCP）\"/> <mytag>secret <mytag>nested</mytag></mytag>！\n数学 1 < 2 且 <code>x</code> 结尾 <Cite/>"
	tags := []string{"Cite", "mytag"}
	want := CleanReplyText(input, tags)

	for _, chunkSize := range []int{1, 2, 3, 5, 7, 13} {
		cleaner := NewReplyCleaner(tags)
		var got string
		for i := 0; i < len(input); i += chunkSize {
			end := i + chunkSize
			if end > len(input) {
				end = len(input)
			}
			got += cleaner.Write(input[i:end])
		}
		got += cleaner.Flush()
		if got != want {
			t.Fatalf("chunkSize=%d: got %q, want %q", chunkSize, got, want)
		}
	}
}
