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
}
