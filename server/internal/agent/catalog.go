package agent

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"log/slog"
	"sort"
	"strings"

	"github.com/eloxt/fairy/server/internal/llm"
)

type ToolSource string

const (
	ToolSourceBuiltinCloud   ToolSource = "builtin_cloud"
	ToolSourceBuiltinServer  ToolSource = "builtin_server"
	ToolSourceConnectorOAuth ToolSource = "connector_oauth"
	ToolSourceRemoteMCP      ToolSource = "remote_mcp"
	ToolSourceBuiltinClient  ToolSource = "builtin_client"
)

type ExecutionTarget string

const (
	ExecutionTargetServer ExecutionTarget = "server"
	ExecutionTargetClient ExecutionTarget = "client"
)

type ToolCategory string

const (
	ToolCategoryCore ToolCategory = "core"
)

type ToolRiskLevel string

const (
	RiskL0Safe  ToolRiskLevel = "L0_SAFE"
	RiskL0UI    ToolRiskLevel = "L0_UI"
	RiskL1Read  ToolRiskLevel = "L1_READ"
	RiskL2Write ToolRiskLevel = "L2_WRITE"
	RiskL3Exec  ToolRiskLevel = "L3_EXEC"
)

const (
	CapsuleModeReadGroup = "read_group"
	CapsuleModeReceipt   = "receipt"
	CapsuleModeHidden    = "hidden"
	CapsuleModeApproval  = "approval"

	DefaultMaxActiveTools       = 32
	MaxAlwaysLoadedCore         = 10
	MaxAutoExpandMCPServerTools = 12

	// V2.10 Track B cloud read-only attachment tools.
	ToolNameAttachmentRead     = "attachment_read"
	ToolNameAttachmentSearch   = "attachment_search"
	SourceKeyBuiltinAttachment = "builtin:attachment"

	// V2.13 always-loaded hidden read-only conversation search tool.
	ToolNameSearchConversations        = "search_conversations"
	SourceKeyBuiltinConversationSearch = "builtin:conversation_search"

	// V4.5 Phase 1 cloud-native Skills tools (AlwaysLoaded: false; skill_read preloaded only when skills >= 1 or skill package attached).
	ToolNameSkillRead      = "skill_read"
	ToolNameSkillSave      = "skill_save"
	ToolNameSkillDelete    = "skill_delete"
	SourceKeyBuiltinSkills = "internal:skills"
)

// BuiltinAttachmentToolIDs returns the fixed monotonic activation order for Track B attachment tools.
func BuiltinAttachmentToolIDs() []string {
	return []string{ToolNameAttachmentRead, ToolNameAttachmentSearch}
}

// BuiltinSkillReadToolIDs returns the fixed monotonic activation slice for preloading skill_read.
func BuiltinSkillReadToolIDs() []string {
	return []string{ToolNameSkillRead}
}

// AppendMonotonicLoadedTools appends candidate tool IDs to existing in fixed order without
// reordering or removing any previously activated prefix entries.
func AppendMonotonicLoadedTools(existing []string, toAdd ...string) ([]string, bool) {
	seen := make(map[string]struct{}, len(existing)+len(toAdd))
	out := make([]string, 0, len(existing)+len(toAdd))
	for _, id := range existing {
		id = strings.TrimSpace(id)
		if id == "" {
			continue
		}
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}
		out = append(out, id)
	}
	changed := false
	for _, id := range toAdd {
		id = strings.TrimSpace(id)
		if id == "" {
			continue
		}
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}
		out = append(out, id)
		changed = true
	}
	return out, changed
}

// ToolDescriptor is the unified V2.4-A metadata model for every tool across cloud built-ins,
// OAuth connectors, remote MCP servers, and (Phase 3) client-side tools.
type ToolDescriptor struct {
	ID               string
	Source           ToolSource
	SourceKey        string
	Target           ExecutionTarget
	Category         ToolCategory
	RiskLevel        ToolRiskLevel
	AlwaysLoaded     bool
	DynamicTail      bool // Mounted at tail only when active (e.g. approval_decide) so prefix stays cacheable
	RequiresApproval bool
	SilentStatus     bool
	CompanionTools   []string
	DisplayLabel     string
	RunningLabel     string
	ActionLabel      string
	CapsuleMode      string // read_group | receipt | hidden | approval
	DomainGroup      string
	SearchKeywords   []string
	RawMCPName       string
	Definition       llm.ToolDefinition
	ProviderName     string
}

// ToolCatalogProvider is an optional interface implemented by ToolProviders to supply rich V2.4-A metadata.
type ToolCatalogProvider interface {
	Descriptors(ctx context.Context, execCtx ExecutionContext) []ToolDescriptor
}

// canonicalCoreOrder defines the deterministic Prompt-Cache-friendly order of always-loaded core tools.
var canonicalCoreOrder = map[string]int{
	ToolNameSendMessage:         0,
	"tool_search":               1,
	"read_tool_overflow":        2,
	"web_search":                3,
	"memory_search":             4,
	"memory_upsert":             5,
	"memory_forget":             6,
	"ask_user_question":         7,
	"approval_decide":           8,
	ToolNameSearchConversations: 9,
}

// builtInCompanions guarantees strong companion bindings even if a provider omits CompanionTools.
var builtInCompanions = map[string][]string{
	"web_search":             {"web_fetch"},
	"shell_exec":             {"shell_output", "shell_kill"},
	"file_write":             {"file_read"},
	"file_edit":              {"file_read"},
	ToolNameAttachmentRead:   {ToolNameAttachmentSearch},
	ToolNameAttachmentSearch: {ToolNameAttachmentRead},
	ToolNameSkillSave:        {ToolNameSkillRead, ToolNameSkillDelete},
	ToolNameSkillDelete:      {ToolNameSkillRead, ToolNameSkillSave},
}

// ToolCatalog holds the resolved snapshot of all tools available for a single turn.
type ToolCatalog struct {
	All           []ToolDescriptor
	ByID          map[string]ToolDescriptor
	ProviderByID  map[string]ToolProvider
	OriginalIDMap map[string]string // disambiguated ID -> original provider tool name
	CoreIDs          []string
	DynamicTailIDs   []string
	DeferredIDs      []string
	ClientOnline     bool
	ClientPlatform   string
	AllowClientTools bool
	IsUnattended     bool
	BrowserMode      string
	hash             string
}

// IsBrowserToolDisabledInReadOnlyMode reports whether toolID is an interactive/write browser tool
// that must be hidden from tool_search / capability overview when the client is in readonly_fallback mode.
func IsBrowserToolDisabledInReadOnlyMode(toolID, browserMode string) bool {
	if browserMode != "readonly_fallback" {
		return false
	}
	switch strings.TrimSpace(toolID) {
	case "browser_click", "browser_type", "browser_press_key", "browser_select",
		"browser_wait_for", "browser_back", "browser_tabs",
		"browser_upload_file", "browser_request_human":
		return true
	default:
		return false
	}
}

func (c *ToolCatalog) Hash() string {
	if c == nil {
		return ""
	}
	if c.hash != "" {
		return c.hash
	}
	h := sha256.New()
	for _, d := range c.All {
		_, _ = h.Write([]byte(d.ID))
		_, _ = h.Write([]byte("|"))
		_, _ = h.Write([]byte(d.DomainGroup))
		_, _ = h.Write([]byte("|"))
		_, _ = h.Write([]byte(d.Definition.Description))
		_, _ = h.Write([]byte("\n"))
	}
	c.hash = hex.EncodeToString(h.Sum(nil))[:16]
	return c.hash
}

// IsLargeMCPServer returns true when a remote MCP server exposes more than MaxAutoExpandMCPServerTools (12) tools.
// Large MCP servers are never auto-expanded as a whole; individual tools must be explicitly matched via tool_search.
func (c *ToolCatalog) IsLargeMCPServer(sourceKey string) bool {
	if c == nil || strings.TrimSpace(sourceKey) == "" {
		return false
	}
	count := 0
	for _, d := range c.All {
		if d.Source == ToolSourceRemoteMCP && d.SourceKey == sourceKey {
			count++
			if count > MaxAutoExpandMCPServerTools {
				return true
			}
		}
	}
	return false
}

// ExpandCompanions performs deterministic BFS closure over CompanionTools, returning unique existing tool IDs.
// Large remote MCP servers (>12 tools) are exempt from automatic companion expansion.
func (c *ToolCatalog) ExpandCompanions(ids []string) []string {
	if c == nil || len(ids) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(ids)*2)
	queue := make([]string, 0, len(ids)*2)
	out := make([]string, 0, len(ids)*2)

	enqueue := func(id string) {
		id = strings.TrimSpace(id)
		if id == "" {
			return
		}
		if _, ok := c.ByID[id]; !ok {
			return
		}
		if _, exists := seen[id]; exists {
			return
		}
		seen[id] = struct{}{}
		queue = append(queue, id)
		out = append(out, id)
	}

	for _, id := range ids {
		enqueue(id)
	}
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		desc := c.ByID[cur]
		if desc.Source == ToolSourceRemoteMCP && c.IsLargeMCPServer(desc.SourceKey) {
			continue
		}
		for _, comp := range desc.CompanionTools {
			enqueue(comp)
		}
		if extras, ok := builtInCompanions[cur]; ok {
			for _, comp := range extras {
				enqueue(comp)
			}
		}
	}
	return out
}

// RenderCapabilityOverview produces a compact (~80-150 token) domain summary of deferred tools
// so the model knows what capabilities can be loaded via tool_search without injecting full schemas.
func (c *ToolCatalog) RenderCapabilityOverview() string {
	if c == nil {
		return ""
	}
	hasDeferred := len(c.DeferredIDs) > 0
	var sb strings.Builder
	if hasDeferred {
		type domainBucket struct {
			name  string
			tools []string
		}
		buckets := make(map[string]*domainBucket)
		for _, id := range c.DeferredIDs {
			if IsBrowserToolDisabledInReadOnlyMode(id, c.BrowserMode) {
				continue
			}
			d := c.ByID[id]
			dg := strings.TrimSpace(d.DomainGroup)
			if dg == "" {
				dg = "Extensions"
			}
			b := buckets[dg]
			if b == nil {
				b = &domainBucket{name: dg}
				buckets[dg] = b
			}
			label := strings.TrimSpace(d.DisplayLabel)
			if label == "" {
				label = d.ID
			}
			b.tools = append(b.tools, label)
		}
		names := make([]string, 0, len(buckets))
		for k := range buckets {
			names = append(names, k)
		}
		sort.Strings(names)

		sb.WriteString("[Available Capabilities]\n")
		sb.WriteString("Beyond currently loaded core tools, call tool_search to load tools from these domains on demand:\n")
		for _, name := range names {
			b := buckets[name]
			examples := b.tools
			if len(examples) > 3 {
				examples = examples[:3]
			}
			sb.WriteString(fmt.Sprintf("- %s (%d tools, e.g.: %s)\n", b.name, len(b.tools), strings.Join(examples, ", ")))
		}
	}
	return strings.TrimSpace(sb.String())
}

// EnforceActiveToolsInvariant constructs the active tool list for an LLM call in strict monotonic order:
//   [core always-loaded tools (canonical order)] + [loaded_tools (activation order, filtered)] + [dynamic tail]
// Enforces hard upper bound maxActive (default 32): never falls back to full catalog; if exceeded,
// keeps all core tools + tools used in current turn + most recently activated loaded tools.
func (c *ToolCatalog) EnforceActiveToolsInvariant(
	loadedIDs []string,
	usedInTurn map[string]bool,
	maxActive int,
) (defs []llm.ToolDefinition, activeIDs []string, pruned bool) {
	if c == nil {
		return nil, nil, false
	}
	if maxActive <= 0 {
		maxActive = DefaultMaxActiveTools
	}

	seen := make(map[string]struct{}, maxActive)
	coreOrdered := make([]string, 0, len(c.CoreIDs))
	for _, id := range c.CoreIDs {
		if _, ok := c.ByID[id]; !ok {
			continue
		}
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}
		coreOrdered = append(coreOrdered, id)
	}

	tailOrdered := make([]string, 0, len(c.DynamicTailIDs))
	for _, id := range c.DynamicTailIDs {
		if _, ok := c.ByID[id]; !ok {
			continue
		}
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}
		tailOrdered = append(tailOrdered, id)
	}

	deferredLoaded := make([]string, 0, len(loadedIDs))
	for _, id := range loadedIDs {
		if _, ok := c.ByID[id]; !ok {
			continue
		}
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}
		deferredLoaded = append(deferredLoaded, id)
	}

	budgetForDeferred := maxActive - len(coreOrdered) - len(tailOrdered)
	if budgetForDeferred < 0 {
		budgetForDeferred = 0
	}

	if len(deferredLoaded) > budgetForDeferred {
		pruned = true
		slog.Warn("active tools invariant exceeded maxActive; pruning oldest unused deferred tools",
			"core_count", len(coreOrdered),
			"loaded_count", len(deferredLoaded),
			"tail_count", len(tailOrdered),
			"max_active", maxActive,
		)
		// Keep all tools used in current turn first, then fill remaining slots with most recently loaded tools,
		// while preserving their original monotonic relative order!
		keep := make(map[string]bool, budgetForDeferred)
		keptCount := 0
		for _, id := range deferredLoaded {
			if usedInTurn[id] && keptCount < budgetForDeferred {
				keep[id] = true
				keptCount++
			}
		}
		for i := len(deferredLoaded) - 1; i >= 0 && keptCount < budgetForDeferred; i-- {
			id := deferredLoaded[i]
			if !keep[id] {
				keep[id] = true
				keptCount++
			}
		}
		filtered := make([]string, 0, keptCount)
		for _, id := range deferredLoaded {
			if keep[id] {
				filtered = append(filtered, id)
			}
		}
		deferredLoaded = filtered
	}

	activeIDs = make([]string, 0, len(coreOrdered)+len(deferredLoaded)+len(tailOrdered))
	activeIDs = append(activeIDs, coreOrdered...)
	activeIDs = append(activeIDs, deferredLoaded...)
	activeIDs = append(activeIDs, tailOrdered...)

	defs = make([]llm.ToolDefinition, 0, len(activeIDs))
	for _, id := range activeIDs {
		defs = append(defs, c.ByID[id].Definition)
	}
	return defs, activeIDs, pruned
}

// EnforceActiveToolsWithPriority enforces the maxActive (32-slot) active tools invariant while
// guaranteeing that requiredIDs (e.g. built-in Track B attachment tools) are monotonically appended
// in fixed order and prioritized over excess external dynamic tools without disturbing the frozen prefix.
func (c *ToolCatalog) EnforceActiveToolsWithPriority(
	loadedIDs []string,
	requiredIDs []string,
	usedInTurn map[string]bool,
	maxActive int,
) (defs []llm.ToolDefinition, activeIDs []string, updatedLoaded []string, pruned bool) {
	if c == nil {
		return nil, nil, nil, false
	}
	if maxActive <= 0 {
		maxActive = DefaultMaxActiveTools
	}

	seen := make(map[string]struct{}, maxActive)
	coreOrdered := make([]string, 0, len(c.CoreIDs))
	for _, id := range c.CoreIDs {
		if _, ok := c.ByID[id]; !ok {
			continue
		}
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}
		coreOrdered = append(coreOrdered, id)
	}

	tailOrdered := make([]string, 0, len(c.DynamicTailIDs))
	for _, id := range c.DynamicTailIDs {
		if _, ok := c.ByID[id]; !ok {
			continue
		}
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}
		tailOrdered = append(tailOrdered, id)
	}

	// Build candidate deferred list: existing frozen prefix first, then newly required IDs in fixed order.
	requiredSet := make(map[string]bool, len(requiredIDs))
	deferredLoaded := make([]string, 0, len(loadedIDs)+len(requiredIDs))
	for _, id := range loadedIDs {
		if _, ok := c.ByID[id]; !ok {
			continue
		}
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}
		deferredLoaded = append(deferredLoaded, id)
	}
	for _, id := range requiredIDs {
		id = strings.TrimSpace(id)
		if id == "" {
			continue
		}
		if _, ok := c.ByID[id]; !ok {
			continue
		}
		requiredSet[id] = true
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}
		deferredLoaded = append(deferredLoaded, id)
	}

	budgetForDeferred := maxActive - len(coreOrdered) - len(tailOrdered)
	if budgetForDeferred < 0 {
		budgetForDeferred = 0
	}

	if len(deferredLoaded) > budgetForDeferred {
		pruned = true
		slog.Warn("active tools invariant exceeded maxActive; preserving frozen prefix and priority tools",
			"core_count", len(coreOrdered),
			"loaded_count", len(deferredLoaded),
			"required_count", len(requiredSet),
			"tail_count", len(tailOrdered),
			"max_active", maxActive,
		)
		keep := make(map[string]bool, budgetForDeferred)
		keptCount := 0
		// 1. Always protect required turn tools (e.g. attachment_read, attachment_search) first.
		for _, id := range deferredLoaded {
			if requiredSet[id] && keptCount < budgetForDeferred {
				keep[id] = true
				keptCount++
			}
		}
		// 2. Protect tools already used in the current turn.
		for _, id := range deferredLoaded {
			if usedInTurn[id] && !keep[id] && keptCount < budgetForDeferred {
				keep[id] = true
				keptCount++
			}
		}
		// 3. Preserve the longest possible frozen prefix from earlier turns, deferring excess tail tools.
		for _, id := range deferredLoaded {
			if !keep[id] && keptCount < budgetForDeferred {
				keep[id] = true
				keptCount++
			}
		}
		filtered := make([]string, 0, keptCount)
		for _, id := range deferredLoaded {
			if keep[id] {
				filtered = append(filtered, id)
			}
		}
		deferredLoaded = filtered
	}

	updatedLoaded = append([]string(nil), deferredLoaded...)

	activeIDs = make([]string, 0, len(coreOrdered)+len(deferredLoaded)+len(tailOrdered))
	activeIDs = append(activeIDs, coreOrdered...)
	activeIDs = append(activeIDs, deferredLoaded...)
	activeIDs = append(activeIDs, tailOrdered...)

	defs = make([]llm.ToolDefinition, 0, len(activeIDs))
	for _, id := range activeIDs {
		defs = append(defs, c.ByID[id].Definition)
	}
	return defs, activeIDs, updatedLoaded, pruned
}

// BuildCatalog builds a unified ToolCatalog across all registered providers, performing global
// collision deduplication (appending _<hash6> when distinct tools share a name) and categorizing
// tools into minimal always-loaded core vs deferred vs dynamic tail.
func (r *ToolRegistry) BuildCatalog(ctx context.Context, execCtx ExecutionContext) *ToolCatalog {
	browserMode := ""
	if execCtx.ClientCapabilities != nil {
		browserMode = strings.TrimSpace(execCtx.ClientCapabilities.BrowserMode)
	}
	cat := &ToolCatalog{
		ByID:             make(map[string]ToolDescriptor),
		ProviderByID:     make(map[string]ToolProvider),
		OriginalIDMap:    make(map[string]string),
		ClientOnline:     execCtx.ClientOnline,
		ClientPlatform:   execCtx.ClientPlatform,
		AllowClientTools: execCtx.AllowClientTools,
		IsUnattended:     execCtx.IsScheduled || execCtx.Unattended,
		BrowserMode:      browserMode,
	}
	if r == nil {
		return cat
	}

	for _, p := range r.providers {
		var descs []ToolDescriptor
		if cp, ok := p.(ToolCatalogProvider); ok {
			descs = cp.Descriptors(ctx, execCtx)
		} else {
			rawDefs := p.Definitions(ctx, execCtx)
			descs = make([]ToolDescriptor, 0, len(rawDefs))
			for _, def := range rawDefs {
				descs = append(descs, synthesizeDescriptor(p.Name(), def))
			}
		}

		for _, d := range descs {
			if strings.TrimSpace(d.ID) == "" {
				d.ID = d.Definition.Name
			}
			if d.ID == "" {
				continue
			}
			origName := d.ID
			d.ProviderName = p.Name()
			if d.Definition.Name == "" {
				d.Definition.Name = d.ID
			}
			if d.Target == "" {
				d.Target = ExecutionTargetServer
			}
			if d.Source == "" {
				d.Source = inferToolSource(p.Name(), d.SourceKey)
			}
			// Defense-in-depth V2.16 gate: builtin_client tools are always available in interactive turns
			// (!IsScheduled && !Unattended) and strictly hidden in scheduled/unattended runs.
			if d.Source == ToolSourceBuiltinClient && (execCtx.IsScheduled || execCtx.Unattended) {
				continue
			}
			if d.RiskLevel == "" {
				d.RiskLevel = RiskL1Read
			}
			if d.CapsuleMode == "" {
				d.CapsuleMode = inferCapsuleMode(d.ID, d.RiskLevel)
			}

			// Global collision deduplication (e.g., two MCP servers producing identical prefix).
			finalID := d.ID
			if _, exists := cat.ByID[finalID]; exists {
				finalID = disambiguateToolID(d.ID, d.SourceKey+":"+d.RawMCPName+":"+p.Name())
				d.ID = finalID
				d.Definition.Name = finalID
			}

			cat.All = append(cat.All, d)
			cat.ByID[finalID] = d
			cat.ProviderByID[finalID] = p
			cat.OriginalIDMap[finalID] = origName

			switch {
			case d.DynamicTail:
				cat.DynamicTailIDs = append(cat.DynamicTailIDs, finalID)
			case d.AlwaysLoaded:
				cat.CoreIDs = append(cat.CoreIDs, finalID)
			default:
				cat.DeferredIDs = append(cat.DeferredIDs, finalID)
			}
		}
	}

	// Sort core tools in canonical fixed order (preserving Prompt Cache prefix stability).
	sort.Slice(cat.CoreIDs, func(i, j int) bool {
		oi, oki := canonicalCoreOrder[cat.CoreIDs[i]]
		oj, okj := canonicalCoreOrder[cat.CoreIDs[j]]
		if oki && okj {
			return oi < oj
		}
		if oki {
			return true
		}
		if okj {
			return false
		}
		return cat.CoreIDs[i] < cat.CoreIDs[j]
	})
	if len(cat.CoreIDs) > MaxAlwaysLoadedCore {
		overflow := cat.CoreIDs[MaxAlwaysLoadedCore:]
		cat.CoreIDs = cat.CoreIDs[:MaxAlwaysLoadedCore]
		cat.DeferredIDs = append(cat.DeferredIDs, overflow...)
	}
	sort.Strings(cat.DeferredIDs)
	sort.Strings(cat.DynamicTailIDs)
	return cat
}

func disambiguateToolID(base, seed string) string {
	sum := sha256.Sum256([]byte(base + "|" + seed))
	suffix := "_" + hex.EncodeToString(sum[:3]) // 7 chars
	maxBase := 64 - len(suffix)
	if len(base) > maxBase {
		base = strings.TrimRight(base[:maxBase], "_")
	}
	return base + suffix
}

func inferToolSource(providerName, sourceKey string) ToolSource {
	switch {
	case strings.HasPrefix(sourceKey, "mcp:"):
		return ToolSourceRemoteMCP
	case strings.HasPrefix(sourceKey, "oauth:"):
		return ToolSourceConnectorOAuth
	case providerName == "external_connectors":
		return ToolSourceConnectorOAuth
	default:
		return ToolSourceBuiltinCloud
	}
}

func inferCapsuleMode(toolID string, risk ToolRiskLevel) string {
	switch toolID {
	case ToolNameSendMessage, "tool_search", "memory_upsert", "memory_forget", "approval_decide", ToolNameSearchConversations,
		ToolNameSkillRead, ToolNameSkillSave, ToolNameSkillDelete:
		return CapsuleModeHidden
	}
	switch risk {
	case RiskL2Write, RiskL3Exec:
		return CapsuleModeApproval
	default:
		// V2.4.1: L0/L1 read-only tools leave zero persisted capsule/trace row in chat timeline.
		return CapsuleModeHidden
	}
}

func synthesizeDescriptor(providerName string, def llm.ToolDefinition) ToolDescriptor {
	d := ToolDescriptor{
		ID:           def.Name,
		Source:       inferToolSource(providerName, ""),
		Target:       ExecutionTargetServer,
		RiskLevel:    RiskL1Read,
		Definition:   def,
		ProviderName: providerName,
	}
	switch def.Name {
	case ToolNameSendMessage:
		d.AlwaysLoaded = true
		d.Category = ToolCategoryCore
		d.RiskLevel = RiskL0Safe
		d.RequiresApproval = false
		d.SilentStatus = true
		d.CapsuleMode = CapsuleModeHidden
		d.Source = ToolSourceBuiltinServer
		d.SourceKey = SourceKeyBuiltinSendMessage
		d.DomainGroup = "Core"
		d.DisplayLabel = "send reply"
	case "tool_search":
		d.AlwaysLoaded = true
		d.CapsuleMode = CapsuleModeHidden
		d.DomainGroup = "Core"
		d.DisplayLabel = "tool search"
	case "read_tool_overflow":
		d.AlwaysLoaded = true
		d.CapsuleMode = CapsuleModeHidden
		d.DomainGroup = "Core"
		d.DisplayLabel = "read overflow output"
		d.RunningLabel = "正在分段读取完整输出…"
		d.ActionLabel = "读取了分段输出"
	case "web_search":
		d.AlwaysLoaded = true
		d.CompanionTools = []string{"web_fetch"}
		d.CapsuleMode = CapsuleModeHidden
		d.DomainGroup = "Web Search"
		d.DisplayLabel = "web search"
		d.RunningLabel = "正在联网搜索…"
		d.ActionLabel = "联网搜索"
	case "web_fetch":
		d.AlwaysLoaded = false
		d.CapsuleMode = CapsuleModeHidden
		d.DomainGroup = "Web Fetch"
		d.DisplayLabel = "fetch webpage"
		d.RunningLabel = "正在读取网页…"
		d.ActionLabel = "读取了网页"
		d.SearchKeywords = []string{"网页", "链接", "抓取", "打开", "阅读", "url", "http", "fetch", "webpage"}
	case "memory_search":
		d.AlwaysLoaded = true
		d.CapsuleMode = CapsuleModeHidden
		d.DomainGroup = "Memory"
		d.DisplayLabel = "search memories"
		d.RunningLabel = "正在检索历史记忆…"
		d.ActionLabel = "查阅了历史记忆"
	case "memory_upsert", "memory_forget":
		d.AlwaysLoaded = true
		d.CapsuleMode = CapsuleModeHidden // PM-1: strictly silent!
		d.DomainGroup = "Memory"
		if def.Name == "memory_upsert" {
			d.DisplayLabel = "save memory"
		} else {
			d.DisplayLabel = "forget memory"
		}
	case ToolNameSearchConversations:
		d.AlwaysLoaded = true
		d.SourceKey = SourceKeyBuiltinConversationSearch
		d.RiskLevel = RiskL1Read
		d.CapsuleMode = CapsuleModeHidden
		d.DomainGroup = "Conversation History"
		d.DisplayLabel = "search past conversations"
	case ToolNameAttachmentRead:
		d.AlwaysLoaded = false
		d.SourceKey = SourceKeyBuiltinAttachment
		d.RiskLevel = RiskL1Read
		d.CapsuleMode = CapsuleModeHidden
		d.CompanionTools = []string{ToolNameAttachmentSearch}
		d.DomainGroup = "Document Attachments"
		d.DisplayLabel = "read attachment"
		d.RunningLabel = "正在阅读附件…"
		d.ActionLabel = "阅读了附件"
		d.SearchKeywords = []string{"附件", "文档", "表格", "pdf", "docx", "xlsx", "pptx", "阅读", "read", "attachment"}
	case ToolNameAttachmentSearch:
		d.AlwaysLoaded = false
		d.SourceKey = SourceKeyBuiltinAttachment
		d.RiskLevel = RiskL1Read
		d.CapsuleMode = CapsuleModeHidden
		d.CompanionTools = []string{ToolNameAttachmentRead}
		d.DomainGroup = "Document Attachments"
		d.DisplayLabel = "search attachment"
		d.RunningLabel = "正在检索附件…"
		d.ActionLabel = "检索了附件"
		d.SearchKeywords = []string{"附件", "文档", "搜索", "查找", "检索", "search", "attachment"}
	case "schedule_create", "schedule_update", "schedule_delete", "schedule_list":
		d.AlwaysLoaded = false
		d.DomainGroup = "Reminders & Schedules"
		d.SearchKeywords = []string{"提醒", "定时", "日程", "闹钟", "计划", "schedule", "reminder", "cron"}
		switch def.Name {
		case "schedule_list":
			d.DisplayLabel = "list reminders"
			d.RunningLabel = "正在查看定时提醒…"
			d.ActionLabel = "查看了定时提醒"
			d.CapsuleMode = CapsuleModeHidden
		case "schedule_create":
			d.DisplayLabel = "create reminder"
			d.RunningLabel = "正在创建定时提醒…"
			d.ActionLabel = "创建了定时提醒"
			d.CapsuleMode = CapsuleModeHidden
		case "schedule_update":
			d.DisplayLabel = "update reminder"
			d.RunningLabel = "正在更新定时提醒…"
			d.ActionLabel = "更新了定时提醒"
			d.CapsuleMode = CapsuleModeHidden
		case "schedule_delete":
			d.DisplayLabel = "delete reminder"
			d.RunningLabel = "正在删除定时提醒…"
			d.ActionLabel = "删除了定时提醒"
			d.CapsuleMode = CapsuleModeHidden
		}
	case "email_list_folders", "email_search", "email_read", "email_download_attachment", "email_send",
		"email_automation_create", "email_automation_list", "email_automation_update", "email_automation_delete":
		d.AlwaysLoaded = false
		d.Source = ToolSourceBuiltinServer
		d.SourceKey = "builtin:email"
		d.DomainGroup = "Email"
		switch def.Name {
		case "email_list_folders":
			d.DisplayLabel = "list email folders"
			d.RunningLabel = "正在查看邮箱文件夹…"
			d.ActionLabel = "查看了邮箱文件夹"
			d.CapsuleMode = CapsuleModeHidden
			d.SearchKeywords = []string{"email", "mail", "folder", "mailbox", "inbox", "imap", "邮箱", "邮件", "文件夹", "收件箱"}
		case "email_search":
			d.DisplayLabel = "search emails"
			d.RunningLabel = "正在检索邮件…"
			d.ActionLabel = "检索了邮件"
			d.CapsuleMode = CapsuleModeHidden
			d.SearchKeywords = []string{"email", "mail", "search", "inbox", "unread", "imap", "邮件", "邮箱", "搜索邮件", "查邮件", "未读"}
		case "email_read":
			d.DisplayLabel = "read email"
			d.RunningLabel = "正在阅读邮件…"
			d.ActionLabel = "阅读了邮件"
			d.CapsuleMode = CapsuleModeHidden
			d.SearchKeywords = []string{"email", "mail", "read", "message", "body", "邮件", "阅读邮件", "查看邮件", "正文"}
		case "email_download_attachment":
			d.DisplayLabel = "download email attachment"
			d.RunningLabel = "正在下载邮件附件…"
			d.ActionLabel = "下载了邮件附件"
			d.CapsuleMode = CapsuleModeHidden
			d.SearchKeywords = []string{"email", "mail", "attachment", "download", "file", "pdf", "邮件", "附件", "下载附件"}
		case "email_send":
			d.RiskLevel = RiskL2Write
			d.RequiresApproval = true
			d.DisplayLabel = "send email"
			d.RunningLabel = "正在发送邮件…"
			d.ActionLabel = "发送了邮件"
			d.CapsuleMode = CapsuleModeApproval
			d.SearchKeywords = []string{"email", "mail", "send", "reply", "compose", "smtp", "发邮件", "发送邮件", "回复邮件", "写邮件"}
		case "email_automation_create":
			d.DisplayLabel = "create email trigger"
			d.RunningLabel = "正在创建邮件触发规则…"
			d.ActionLabel = "创建了邮件触发规则"
			d.CapsuleMode = CapsuleModeHidden
			d.SearchKeywords = []string{"email", "mail", "automation", "trigger", "rule", "watch", "monitor", "notify", "alert", "邮件触发", "邮件提醒", "监控邮件", "自动提醒", "新邮件"}
		case "email_automation_list":
			d.DisplayLabel = "list email triggers"
			d.RunningLabel = "正在查看邮件触发规则…"
			d.ActionLabel = "查看了邮件触发规则"
			d.CapsuleMode = CapsuleModeHidden
			d.SearchKeywords = []string{"email", "mail", "automation", "trigger", "rule", "list", "邮件触发", "邮件规则", "查看邮件提醒"}
		case "email_automation_update":
			d.DisplayLabel = "update email trigger"
			d.RunningLabel = "正在更新邮件触发规则…"
			d.ActionLabel = "更新了邮件触发规则"
			d.CapsuleMode = CapsuleModeHidden
			d.SearchKeywords = []string{"email", "mail", "automation", "trigger", "rule", "update", "pause", "resume", "修改邮件规则", "暂停邮件触发", "恢复邮件触发"}
		case "email_automation_delete":
			d.DisplayLabel = "delete email trigger"
			d.RunningLabel = "正在删除邮件触发规则…"
			d.ActionLabel = "删除了邮件触发规则"
			d.CapsuleMode = CapsuleModeHidden
			d.SearchKeywords = []string{"email", "mail", "automation", "trigger", "rule", "delete", "remove", "删除邮件规则", "取消邮件触发"}
		}
	default:
		d.AlwaysLoaded = false
		d.DisplayLabel = def.Name
		d.CapsuleMode = CapsuleModeHidden
		switch {
		case strings.HasPrefix(def.Name, "mcp_"):
			d.Source = ToolSourceRemoteMCP
			d.DomainGroup = "External Connectors"
			d.SearchKeywords = []string{"mcp", "外部", "插件", "工具"}
		default:
			d.DomainGroup = "Extensions"
		}
	}
	return d
}
