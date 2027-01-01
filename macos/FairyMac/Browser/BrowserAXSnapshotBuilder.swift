import CryptoKit
import FairyCore
import Foundation

// MARK: - Accessibility Snapshot Target & Output

/// Locates an interactive element referenced by a compact snapshot ref (e.g. `e12`).
public struct BrowserElementRefTarget: Sendable, Equatable {
    public let ref: String
    public let role: String
    public let name: String
    public let backendDOMNodeId: Int?
    public let selector: String?
    public let isProtected: Bool

    public init(
        ref: String,
        role: String,
        name: String,
        backendDOMNodeId: Int? = nil,
        selector: String? = nil,
        isProtected: Bool = false
    ) {
        self.ref = ref
        self.role = role
        self.name = name
        self.backendDOMNodeId = backendDOMNodeId
        self.selector = selector
        self.isProtected = isProtected
    }
}

/// Structured result of building a paginated, numbered accessibility tree snapshot.
public struct BrowserSnapshotOutput: Sendable, Equatable {
    public let tree: String
    public let totalLines: Int
    public let returnedLines: Int
    public let startLine: Int
    public let truncated: Bool
    public let documentVersion: String
    public let refMap: [String: BrowserElementRefTarget]

    public init(
        tree: String,
        totalLines: Int,
        returnedLines: Int,
        startLine: Int,
        truncated: Bool,
        documentVersion: String,
        refMap: [String: BrowserElementRefTarget]
    ) {
        self.tree = tree
        self.totalLines = totalLines
        self.returnedLines = returnedLines
        self.startLine = startLine
        self.truncated = truncated
        self.documentVersion = documentVersion
        self.refMap = refMap
    }
}

/// Simplified node input used by both CDP `Accessibility.getFullAXTree` and `WKWebView` JS extraction.
public struct BrowserAXRawNode: Sendable, Equatable {
    public let nodeId: String
    public let role: String
    public let name: String
    public let value: String?
    public let ignored: Bool
    public let isProtected: Bool
    public let backendDOMNodeId: Int?
    public let selector: String?
    public let childIds: [String]
    public let depth: Int

    public init(
        nodeId: String,
        role: String,
        name: String,
        value: String? = nil,
        ignored: Bool = false,
        isProtected: Bool = false,
        backendDOMNodeId: Int? = nil,
        selector: String? = nil,
        childIds: [String] = [],
        depth: Int = 0
    ) {
        self.nodeId = nodeId
        self.role = role
        self.name = name
        self.value = value
        self.ignored = ignored
        self.isProtected = isProtected
        self.backendDOMNodeId = backendDOMNodeId
        self.selector = selector
        self.childIds = childIds
        self.depth = depth
    }
}

// MARK: - Accessibility Snapshot Builder

/// Converts raw CDP `Accessibility.getFullAXTree` payloads (or `WKWebView` DOM snapshots)
/// into compact, deterministic, paginated text snapshots with `[e1]`..`[eN]` interactive refs.
public enum BrowserAXSnapshotBuilder {
    public static let defaultMaxLines = 200
    public static let hardMaxLines = 400
    public static let maxLineCharacters = 220

    private static let interactiveRoles: Set<String> = [
        "button",
        "link",
        "textbox",
        "searchbox",
        "combobox",
        "checkbox",
        "radio",
        "menuitem",
        "menuitemcheckbox",
        "menuitemradio",
        "tab",
        "switch",
        "slider",
        "spinbutton",
        "option",
        "listbox",
        "treeitem",
        "fileupload",
    ]

    private static let informativeNonInteractiveRoles: Set<String> = [
        "heading",
        "statictext",
        "text",
        "paragraph",
        "img",
        "image",
        "listitem",
        "cell",
        "columnheader",
        "rowheader",
        "label",
        "labeltext",
        "status",
        "alert",
        "dialog",
        "navigation",
        "main",
        "form",
        "region",
        "table",
        "article",
        "banner",
    ]

    /// Parses the `nodes` array returned by CDP `Accessibility.getFullAXTree` into flattened depth-annotated nodes.
    public static func parseCDPAXTree(_ result: JSONValue) -> [BrowserAXRawNode] {
        guard case .array(let rawNodes) = result["nodes"] else {
            return []
        }

        var byId: [String: BrowserAXRawNode] = [:]
        var orderedIds: [String] = []
        var childIdSet = Set<String>()

        for entry in rawNodes {
            guard case .object(let obj) = entry else { continue }
            let nodeId = obj["nodeId"]?.stringValue ?? ""
            guard !nodeId.isEmpty else { continue }

            let ignored = obj["ignored"]?.boolValue ?? false
            let role = extractAXValueString(obj["role"]).lowercased()
            let name = extractAXValueString(obj["name"])
            let isProtected = extractProtectedFlag(obj["properties"])
            let rawValue = extractAXValueString(obj["value"])
            let sanitizedValue: String? = isProtected
                ? (rawValue.isEmpty ? nil : "[redacted]")
                : (rawValue.isEmpty ? nil : rawValue)
            let backendId = obj["backendDOMNodeId"]?.intValue
            var children: [String] = []
            if case .array(let arr) = obj["childIds"] {
                for item in arr {
                    if let cid = item.stringValue, !cid.isEmpty {
                        children.append(cid)
                        childIdSet.insert(cid)
                    }
                }
            }

            let node = BrowserAXRawNode(
                nodeId: nodeId,
                role: role,
                name: name,
                value: sanitizedValue,
                ignored: ignored,
                isProtected: isProtected,
                backendDOMNodeId: backendId,
                childIds: children,
                depth: 0
            )
            byId[nodeId] = node
            orderedIds.append(nodeId)
        }

        guard !orderedIds.isEmpty else { return [] }

        var roots = orderedIds.filter { !childIdSet.contains($0) }
        if roots.isEmpty {
            roots = [orderedIds[0]]
        }

        var flattened: [BrowserAXRawNode] = []
        var visited = Set<String>()

        func dfs(_ id: String, depth: Int) {
            guard visited.insert(id).inserted, let node = byId[id] else { return }
            let effectiveDepth = node.ignored ? depth : depth + 1
            if !node.ignored {
                flattened.append(BrowserAXRawNode(
                    nodeId: node.nodeId,
                    role: node.role,
                    name: node.name,
                    value: node.value,
                    ignored: false,
                    isProtected: node.isProtected,
                    backendDOMNodeId: node.backendDOMNodeId,
                    selector: node.selector,
                    childIds: node.childIds,
                    depth: min(depth, 10)
                ))
            }
            for child in node.childIds {
                dfs(child, depth: effectiveDepth)
            }
        }

        for rootId in roots {
            dfs(rootId, depth: 0)
        }
        return flattened
    }

    /// Builds a paginated, numbered accessibility tree snapshot from flattened nodes.
    public static func build(
        nodes: [BrowserAXRawNode],
        maxLines: Int = defaultMaxLines,
        startLine: Int = 1,
        interactiveOnly: Bool = false
    ) -> BrowserSnapshotOutput {
        let effectiveMaxLines = max(1, min(hardMaxLines, maxLines))
        let effectiveStartLine = max(1, startLine)

        var lines: [String] = []
        var refMap: [String: BrowserElementRefTarget] = [:]
        var nextRefNumber = 1

        for node in nodes where !node.ignored {
            let role = node.role.trimmingCharacters(in: .whitespacesAndNewlines).lowercased()
            let cleanName = collapseWhitespace(node.name)
            let rawCleanValue = node.value.map(collapseWhitespace) ?? ""
            let cleanValue = node.isProtected ? (rawCleanValue.isEmpty ? "" : "[redacted]") : rawCleanValue

            let isInteractive = interactiveRoles.contains(role)
            if interactiveOnly && !isInteractive {
                continue
            }
            if !isInteractive {
                guard informativeNonInteractiveRoles.contains(role),
                      !cleanName.isEmpty || !cleanValue.isEmpty
                else {
                    continue
                }
            }

            let indent = String(repeating: "  ", count: max(0, min(node.depth, 6)))
            var line = indent

            if isInteractive {
                let ref = "e\(nextRefNumber)"
                nextRefNumber += 1
                refMap[ref] = BrowserElementRefTarget(
                    ref: ref,
                    role: role,
                    name: cleanName,
                    backendDOMNodeId: node.backendDOMNodeId,
                    selector: node.selector,
                    isProtected: node.isProtected
                )
                line += "[\(ref)] \(role)"
            } else {
                line += role
            }

            if !cleanName.isEmpty {
                line += " \"\(truncate(cleanName, maxChars: 120))\""
            }
            if !cleanValue.isEmpty && cleanValue != cleanName {
                line += " value=\"\(truncate(cleanValue, maxChars: 80))\""
            }

            lines.append(truncate(line, maxChars: maxLineCharacters))
        }

        let totalLines = lines.count
        let startIndex = min(totalLines, effectiveStartLine - 1)
        let endIndex = min(totalLines, startIndex + effectiveMaxLines)
        let slice = startIndex < endIndex ? Array(lines[startIndex..<endIndex]) : []
        let truncated = endIndex < totalLines

        let numbered = slice.enumerated().map { idx, content in
            "\(startIndex + idx + 1): \(content)"
        }
        var treeText = numbered.joined(separator: "\n")
        if truncated {
            treeText += "\n... (\(totalLines - endIndex) more lines; call browser_snapshot with start_line=\(endIndex + 1))"
        }
        if treeText.isEmpty {
            treeText = "(empty page)"
        }

        let digest = SHA256.hash(data: Data(lines.joined(separator: "\n").utf8))
        let docVersion = "v-" + digest.prefix(6).map { String(format: "%02x", $0) }.joined()

        return BrowserSnapshotOutput(
            tree: treeText,
            totalLines: totalLines,
            returnedLines: slice.count,
            startLine: effectiveStartLine,
            truncated: truncated,
            documentVersion: docVersion,
            refMap: refMap
        )
    }

    // MARK: - Helpers

    private static let sensitiveAutocompleteTokens: Set<String> = [
        "current-password",
        "new-password",
        "one-time-code",
        "cc-number",
        "cc-csc",
        "cc-exp",
        "cc-exp-month",
        "cc-exp-year",
    ]

    private static func extractProtectedFlag(_ properties: JSONValue?) -> Bool {
        guard case .array(let props) = properties else { return false }
        for prop in props {
            guard case .object(let dict) = prop,
                  let propName = dict["name"]?.stringValue?.lowercased()
            else { continue }
            if propName == "protected" {
                if dict["value"]?.boolValue == true {
                    return true
                }
                if case .object(let inner) = dict["value"], inner["value"]?.boolValue == true {
                    return true
                }
            } else if propName == "autocomplete" {
                let rawAC = extractAXValueString(dict["value"]).lowercased()
                for token in rawAC.split(whereSeparator: \.isWhitespace) {
                    if sensitiveAutocompleteTokens.contains(String(token)) {
                        return true
                    }
                }
            }
        }
        return false
    }

    private static func extractAXValueString(_ value: JSONValue?) -> String {
        guard let value else { return "" }
        if let str = value.stringValue {
            return str
        }
        if case .object(let obj) = value, let inner = obj["value"] {
            if let str = inner.stringValue {
                return str
            }
            if let num = inner.intValue {
                return String(num)
            }
            if let b = inner.boolValue {
                return b ? "true" : "false"
            }
        }
        return ""
    }

    private static func collapseWhitespace(_ raw: String) -> String {
        raw.components(separatedBy: .whitespacesAndNewlines)
            .filter { !$0.isEmpty }
            .joined(separator: " ")
    }

    private static func truncate(_ raw: String, maxChars: Int) -> String {
        guard raw.count > maxChars, maxChars > 3 else { return raw }
        return String(raw.prefix(maxChars - 1)) + "…"
    }
}
