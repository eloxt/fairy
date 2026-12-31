import Foundation
import Testing
@testable import FairyCore

@Suite("Markdown Module Tests")
struct MarkdownTests {
    @Test("Link sanitizer allows safe schemes and rejects javascript:, data:, vbscript:, file:, and unknown schemes")
    func unsafeLinkSchemeSanitization() {
        #expect(MarkdownBlockParser.isSafeLinkDestination("https://example.com") == true)
        #expect(MarkdownBlockParser.isSafeLinkDestination("http://example.com/path?a=1#b") == true)
        #expect(MarkdownBlockParser.isSafeLinkDestination("mailto:team@example.com") == true)
        #expect(MarkdownBlockParser.isSafeLinkDestination("tel:+1234567890") == true)
        #expect(MarkdownBlockParser.isSafeLinkDestination("fairy://bot/b1") == true)
        #expect(MarkdownBlockParser.isSafeLinkDestination("/docs/guide:v1") == true)
        #expect(MarkdownBlockParser.isSafeLinkDestination("#section:intro") == true)

        #expect(MarkdownBlockParser.isSafeLinkDestination("") == false)
        #expect(MarkdownBlockParser.isSafeLinkDestination("   \n\t  ") == false)
        #expect(MarkdownBlockParser.isSafeLinkDestination("javascript:alert(1)") == false)
        #expect(MarkdownBlockParser.isSafeLinkDestination("  JaVa\tScRiPt:alert(1)") == false)
        #expect(MarkdownBlockParser.isSafeLinkDestination("data:text/html,<script>alert(1)</script>") == false)
        #expect(MarkdownBlockParser.isSafeLinkDestination("vbscript:msgbox(1)") == false)
        #expect(MarkdownBlockParser.isSafeLinkDestination("file:///etc/passwd") == false)
        #expect(MarkdownBlockParser.isSafeLinkDestination("applescript://com.apple.scripteditor") == false)
        #expect(MarkdownBlockParser.isSafeLinkDestination("ftp://files.example.com/archive.zip") == false)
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

    @Test("StreamPacer actor delivers initial delta immediately and flushes coalesced deltas cleanly")
    func streamPacerActorPushAndFlush() async {
        actor Collector {
            var chunks: [String] = []
            func append(_ chunk: String) {
                chunks.append(chunk)
            }
        }
        let collector = Collector()
        let pacer = StreamPacer(intervalSeconds: 0.5) { chunk in
            await collector.append(chunk)
        }

        await pacer.push("Hello")
        await pacer.push(", ")
        await pacer.push("world!")
        await pacer.flush()
        await pacer.flush()

        let emitted = await collector.chunks
        #expect(emitted == ["Hello", ", world!"])
    }

    // MARK: - Pure Single Markdown Table Detection

    @Test("isPureSingleMarkdownTable accepts valid pure GFM tables including alignments, escaped pipes, CRLF, and header-only")
    func pureSingleMarkdownTableValidCases() {
        // Standard 2+ column table with outer pipes
        #expect(MarkdownBlockParser.isPureSingleMarkdownTable("""
        | Name | Role | Status |
        | --- | --- | --- |
        | Alice | Eng | Active |
        | Bob | PM | Away |
        """) == true)

        // Unpiped 2+ column GFM table
        #expect(MarkdownBlockParser.isPureSingleMarkdownTable("""
        Metric | Value
        --- | ---
        Latency | 18ms
        """) == true)

        // Single-column table with explicit outer pipes (`|...|`)
        #expect(MarkdownBlockParser.isPureSingleMarkdownTable("""
        | Item |
        | --- |
        | Alpha |
        | Beta |
        """) == true)

        // Leading and trailing blank lines + CRLF line endings
        #expect(MarkdownBlockParser.isPureSingleMarkdownTable(
            "\r\n  \r\n| A | B |\r\n| :--- | ---: |\r\n| 1 | 2 |\r\n\r\n"
        ) == true)

        // Alignment colons (:---, :---:, ---:, :-)
        #expect(MarkdownBlockParser.isPureSingleMarkdownTable("""
        | Left | Center | Right | Short |
        | :--- | :---: | ---: | :-: |
        | a | b | c | d |
        """) == true)

        // Escaped pipe `\|` inside header and body cells (does not change header column count)
        #expect(MarkdownBlockParser.isPureSingleMarkdownTable("""
        | Expr `a\\|b` | Meaning |
        | :--- | :--- |
        | `x\\|y` | Bitwise OR |
        | `c\\\\` | Escaped backslash before pipe |
        """) == true)

        // Header + delimiter only (0 body rows)
        #expect(MarkdownBlockParser.isPureSingleMarkdownTable("""
        | Col A | Col B |
        | --- | --- |
        """) == true)

        // Up to 3 leading spaces allowed by CommonMark/GFM
        #expect(MarkdownBlockParser.isPureSingleMarkdownTable(
            "   | K | V |\n   | --- | --- |\n   | a | b |"
        ) == true)
    }

    @Test("isPureSingleMarkdownTable rejects mixed prose, glued trailing text, multiple tables, headings, code fences, and streaming 1-line headers")
    func pureSingleMarkdownTableInvalidCases() {
        // Empty / whitespace only
        #expect(MarkdownBlockParser.isPureSingleMarkdownTable("") == false)
        #expect(MarkdownBlockParser.isPureSingleMarkdownTable("   \n\t\n  ") == false)

        // Streaming partial line 1 (header only, no delimiter yet)
        #expect(MarkdownBlockParser.isPureSingleMarkdownTable("| Name | Value |") == false)

        // Mixed prose before table
        #expect(MarkdownBlockParser.isPureSingleMarkdownTable("""
        Here is the comparison:

        | A | B |
        | --- | --- |
        | 1 | 2 |
        """) == false)

        // Mixed prose after table with blank line
        #expect(MarkdownBlockParser.isPureSingleMarkdownTable("""
        | A | B |
        | --- | --- |
        | 1 | 2 |

        Let me know if you want more details.
        """) == false)

        // Table immediately followed by prose WITHOUT blank line (must not swallow prose!)
        #expect(MarkdownBlockParser.isPureSingleMarkdownTable("""
        | A | B |
        | --- | --- |
        | 1 | 2 |
        Summary note glued directly below.
        """) == false)

        // Two tables separated by blank line
        #expect(MarkdownBlockParser.isPureSingleMarkdownTable("""
        | A | B |
        | --- | --- |
        | 1 | 2 |

        | C | D |
        | --- | --- |
        | 3 | 4 |
        """) == false)

        // Heading + table
        #expect(MarkdownBlockParser.isPureSingleMarkdownTable("""
        ## Results
        | A | B |
        | --- | --- |
        | 1 | 2 |
        """) == false)

        // Fenced code block wrapping a table (``` and ~~~)
        #expect(MarkdownBlockParser.isPureSingleMarkdownTable("""
        ```markdown
        | A | B |
        | --- | --- |
        | 1 | 2 |
        ```
        """) == false)

        #expect(MarkdownBlockParser.isPureSingleMarkdownTable("""
        ~~~
        | A | B |
        | --- | --- |
        ~~~
        """) == false)

        // Blockquote, bullet list, ordered list, HTML block prefixes
        #expect(MarkdownBlockParser.isPureSingleMarkdownTable("""
        > | A | B |
        > | --- | --- |
        > | 1 | 2 |
        """) == false)

        #expect(MarkdownBlockParser.isPureSingleMarkdownTable("""
        - A | B
        --- | ---
        1 | 2
        """) == false)

        #expect(MarkdownBlockParser.isPureSingleMarkdownTable("""
        1. A | B
        --- | ---
        1 | 2
        """) == false)

        #expect(MarkdownBlockParser.isPureSingleMarkdownTable("""
        <div> | A | B |
        --- | --- | ---
        """) == false)

        #expect(MarkdownBlockParser.isPureSingleMarkdownTable("""
        <!-- comment | pipe -->
        --- | ---
        """) == false)

        // 4-space indented code block
        #expect(MarkdownBlockParser.isPureSingleMarkdownTable(
            "    | A | B |\n    | --- | --- |\n    | 1 | 2 |"
        ) == false)

        // Single-column without explicit outer pipes (prevents stray pipe false positive)
        #expect(MarkdownBlockParser.isPureSingleMarkdownTable("""
        | Header
        | ---
        | Row
        """) == false)

        #expect(MarkdownBlockParser.isPureSingleMarkdownTable("""
        Header |
        --- |
        Row |
        """) == false)

        // Mismatched column count between header and delimiter
        #expect(MarkdownBlockParser.isPureSingleMarkdownTable("""
        | A | B | C |
        | --- | --- |
        | 1 | 2 | 3 |
        """) == false)

        // Invalid delimiter cells (colon without dashes, invalid chars, empty cell)
        #expect(MarkdownBlockParser.isPureSingleMarkdownTable("""
        | A | B |
        | : | --- |
        | 1 | 2 |
        """) == false)

        #expect(MarkdownBlockParser.isPureSingleMarkdownTable("""
        | A | B |
        | :: | --- |
        | 1 | 2 |
        """) == false)

        #expect(MarkdownBlockParser.isPureSingleMarkdownTable("""
        | A | B |
        | === | === |
        | 1 | 2 |
        """) == false)

        // Body row with only an escaped pipe (no unescaped pipe)
        #expect(MarkdownBlockParser.isPureSingleMarkdownTable("""
        | A | B |
        | --- | --- |
        prose with \\| escaped pipe only
        """) == false)
    }
}
