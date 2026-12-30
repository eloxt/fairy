import Foundation
import Testing
@testable import FairyCore

@Suite("Markdown Module Tests")
struct MarkdownTests {
    @Test("GFM block parser handles headings, lists, task items, blockquotes, tables, code blocks, thematic break, and safe inlines")
    func gfmFullFeatureParsing() throws {
        let md = """
        # Fairy 标题

        普通段落包含 **加粗**、*斜体*、~~删除线~~、`inline_code` 和 [安全链接](https://fairy.example.com)。

        ---

        > 引用里的 **重要内容**

        - [x] 已完成任务
        - [ ] 待办任务

        | 列A | 列B | 列C |
        | :--- | :---: | ---: |
        | 1 | 2 | 3 |

        ```swift
        let x = 42
        ```
        """
        let blocks = MarkdownBlockParser.parse(md)
        #expect(blocks.count == 7)

        if case .heading(let level, _) = blocks[0].kind {
            #expect(level == 1)
        } else {
            Issue.record("Expected heading at index 0")
        }

        if case .thematicBreak = blocks[2].kind {
            // ok
        } else {
            Issue.record("Expected thematicBreak at index 2")
        }

        if case .blockquote(let inner) = blocks[3].kind {
            #expect(inner.count == 1)
        } else {
            Issue.record("Expected blockquote at index 3")
        }

        if case .list(let ordered, _, let items) = blocks[4].kind {
            #expect(ordered == false)
            #expect(items.count == 2)
            #expect(items[0].checked == true)
            #expect(items[1].checked == false)
        } else {
            Issue.record("Expected task list at index 4")
        }

        if case .table(let headers, let alignments, let rows) = blocks[5].kind {
            #expect(headers.count == 3)
            #expect(alignments == [.left, .center, .right])
            #expect(rows.count == 1)
        } else {
            Issue.record("Expected GFM table at index 5")
        }

        if case .codeBlock(let lang, let code, let closed) = blocks[6].kind {
            #expect(lang == "swift")
            #expect(code == "let x = 42")
            #expect(closed == true)
        } else {
            Issue.record("Expected closed swift codeBlock at index 6")
        }
    }

    @Test("Link sanitizer rejects javascript:, data:, vbscript:, file: schemes and degrades safely to plain text")
    func unsafeLinkSchemeSanitization() {
        #expect(MarkdownBlockParser.isSafeLinkDestination("https://example.com") == true)
        #expect(MarkdownBlockParser.isSafeLinkDestination("fairy://bot/b1") == true)
        #expect(MarkdownBlockParser.isSafeLinkDestination("javascript:alert(1)") == false)
        #expect(MarkdownBlockParser.isSafeLinkDestination("  JaVa\tScRiPt:alert(1)") == false)
        #expect(MarkdownBlockParser.isSafeLinkDestination("data:text/html,<script>alert(1)</script>") == false)
        #expect(MarkdownBlockParser.isSafeLinkDestination("vbscript:msgbox(1)") == false)
        #expect(MarkdownBlockParser.isSafeLinkDestination("file:///etc/passwd") == false)

        let inlines = MarkdownBlockParser.parseInlines("[点我](javascript:alert(1))")
        #expect(inlines == [.text("点我")])
    }

    @Test("IncrementalMarkdownState keeps finalized block IDs and hashes 100% stable across streaming appends")
    func incrementalStreamingStability() {
        var state = IncrementalMarkdownState()

        state.update(fullText: "# 第一节\n\n第一段完整内容。\n\n正在流式输入")
        #expect(state.finalizedBlocks.count == 2)
        let savedIDs = state.finalizedBlocks.map(\.id)
        let savedHashes = state.finalizedBlocks.map(\.contentHash)

        // Append more text to trailing paragraph + start a code block
        state.update(fullText: "# 第一节\n\n第一段完整内容。\n\n正在流式输入更多的文字\n\n```go\nfmt.Println")
        #expect(state.finalizedBlocks.count == 3)
        #expect(Array(state.finalizedBlocks.prefix(2)).map(\.id) == savedIDs)
        #expect(Array(state.finalizedBlocks.prefix(2)).map(\.contentHash) == savedHashes)

        if case .codeBlock(let lang, _, let isClosed) = state.trailingBlocks.last?.kind {
            #expect(lang == "go")
            #expect(isClosed == false)
        } else {
            Issue.record("Expected unclosed trailing go codeBlock")
        }

        // Close code block and finalize
        state.update(fullText: "# 第一节\n\n第一段完整内容。\n\n正在流式输入更多的文字\n\n```go\nfmt.Println(\"ok\")\n```")
        state.finalize()
        #expect(state.trailingBlocks.isEmpty)
        #expect(state.finalizedBlocks.count == 4)
        #expect(Array(state.finalizedBlocks.prefix(2)).map(\.id) == savedIDs)
    }

    @Test("StreamPacerEngine coalesces rapid SSE deltas within 33ms window and flushes cleanly")
    func streamPacerCoalescing() {
        var pacer = StreamPacerEngine(intervalSeconds: 0.033)
        // First delta emits immediately
        #expect(pacer.receive("A", at: 1.000) == "A")
        // Deltas inside 33ms window coalesce
        #expect(pacer.receive("B", at: 1.010) == nil)
        #expect(pacer.receive("C", at: 1.020) == nil)
        // Once >= 33ms passes, coalesced text emits together
        #expect(pacer.receive("D", at: 1.035) == "BCD")
        // Remaining buffered delta flushes on done
        #expect(pacer.receive("E", at: 1.040) == nil)
        #expect(pacer.flush(at: 1.045) == "E")
        #expect(pacer.flush(at: 1.050) == nil)
    }

    @Test("NativeHighlighter highlights all supported languages with contiguous valid String.Index ranges and 100% text fidelity")
    func nativeHighlighterAllLanguagesFidelity() {
        let samples: [(String, String)] = [
            ("swift", "public struct Foo: Sendable {\n    // 中文注释 🚀\n    let count: Int = 42\n    func run() -> String { return \"ok\" }\n}"),
            ("go", "package main\n// comment\nfunc main() { x := 10; _ = \"hi\" }"),
            ("python", "# py\ndef greet(name: str) -> str:\n    return '你好'"),
            ("typescript", "export async function fetchAll(id: number): Promise<string> { return `v-${id}`; }"),
            ("javascript", "const fn = (a) => a + 1; /* block */"),
            ("json", "{\"key\": \"value\", \"count\": 12, \"ok\": true}"),
            ("sql", "SELECT id, name FROM bots WHERE seq > 10 -- filter"),
            ("bash", "#!/bin/bash\nexport FOO=\"bar\"\necho $FOO"),
            ("yaml", "# cfg\nname: fairy\nenabled: true\nport: 8080"),
            ("rust", "pub fn add(a: i32, b: i32) -> i32 { a + b }"),
            ("html", "<!-- hi --><div class=\"a\">文本</div>"),
            ("css", "/* style */ .btn { display: flex; }"),
            ("diff", "@@ -1,2 +1,2 @@\n-old line\n+new line\n context"),
        ]

        for (lang, code) in samples {
            let tokens = NativeHighlighter.highlight(code, language: lang)
            #expect(!tokens.isEmpty, "Language \(lang) produced no tokens")

            var cursor = code.startIndex
            var reconstructed = ""
            for token in tokens {
                #expect(token.range.lowerBound == cursor, "Non-contiguous token in \(lang)")
                #expect(token.range.lowerBound < token.range.upperBound, "Empty token in \(lang)")
                reconstructed.append(contentsOf: code[token.range])
                cursor = token.range.upperBound
            }
            #expect(cursor == code.endIndex, "Did not reach endIndex in \(lang)")
            #expect(reconstructed == code, "Text fidelity mismatch in \(lang)")

            // Verify at least one non-plain token was recognized for each non-plain language
            let hasSyntaxHighlight = tokens.contains(where: { $0.kind != .plain })
            #expect(hasSyntaxHighlight, "Expected syntax tokens in \(lang)")
        }
    }

    @Test("P2-8: NativeHighlighter emits zero empty ranges in YAML blank/colon lines and handles HTML <!--> safely")
    func p28YAMLBlankLinesAndHTMLShortComment() {
        let yaml = "a: 1\n\n: leading_colon\nb: true\n"
        let yamlTokens = NativeHighlighter.highlight(yaml, language: .yaml)
        var cursor = yaml.startIndex
        for tok in yamlTokens {
            #expect(tok.range.lowerBound == cursor)
            #expect(tok.range.lowerBound < tok.range.upperBound)
            cursor = tok.range.upperBound
        }
        #expect(cursor == yaml.endIndex)

        // HTML `<!-->` must NOT prematurely close on its own opening marker
        let shortComment = "<!-->still comment"
        let htmlTokens = NativeHighlighter.highlight(shortComment, language: .html)
        #expect(htmlTokens.count == 1)
        #expect(htmlTokens[0].kind == .comment)
        #expect(String(shortComment[htmlTokens[0].range]) == shortComment)
    }

    @Test("P2-9: MarkdownBlockParser preserves nested list indentLevel")
    func p29NestedListIndentLevel() {
        let md = """
        - Level 0
          - Level 1
            - Level 2
        \t- Tab Level 1
        """
        let blocks = MarkdownBlockParser.parse(md)
        #expect(blocks.count == 1)
        if case .list(let ordered, _, let items) = blocks[0].kind {
            #expect(ordered == false)
            #expect(items.map(\.indentLevel) == [0, 1, 2, 1])
        } else {
            Issue.record("Expected list block")
        }
    }
}
