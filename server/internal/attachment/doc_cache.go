package attachment

import (
	"container/list"
	"fmt"
	"sync"
	"time"
)

const (
	// DefaultDocCacheMaxTotalBytes caps the in-process parsed document index cache at 64 MiB.
	DefaultDocCacheMaxTotalBytes int64 = 64 * 1024 * 1024
	// DefaultDocCacheMaxEntryBytes skips caching single parsed documents larger than 4 MiB.
	DefaultDocCacheMaxEntryBytes int64 = 4 * 1024 * 1024
	// DefaultDocCacheTTL is the expiration duration for parsed document cache entries.
	DefaultDocCacheTTL = 5 * time.Minute
)

// DocFormat identifies the parsed document format for Track B read/search tools.
type DocFormat string

const (
	DocFormatText DocFormat = "text"
	DocFormatPDF  DocFormat = "pdf"
	DocFormatDOCX DocFormat = "docx"
	DocFormatXLSX DocFormat = "xlsx"
	DocFormatPPTX DocFormat = "pptx"
)

// DocHeading records an H1-H3 heading and its 1-indexed logical line number in a DOCX document.
type DocHeading struct {
	Level int
	Title string
	Line  int
}

// XLSXRow holds a single non-empty row in an Excel worksheet with its 1-indexed Excel row number.
type XLSXRow struct {
	RowNum int
	Cells  []string
}

// XLSXSheet holds decoded read-only table data for one worksheet.
type XLSXSheet struct {
	Name         string
	Rows         []XLSXRow
	NonEmptyRows int
	MaxCols      int
	Truncated    bool
}

// PPTXSlide holds decoded text and speaker notes for one presentation slide in true playback order.
type PPTXSlide struct {
	Number     int
	Title      string
	BodyLines  []string
	NotesLines []string
}

// ParsedDocument holds lightweight decoded read-only index structures for a single attachment.
// Raw image bytes are NEVER stored in ParsedDocument.
type ParsedDocument struct {
	Format                DocFormat
	Filename              string
	SizeBytes             int64
	Encoding              string
	FromExtractedFallback bool
	EstimatedBytes        int64

	// Text / DOCX lines (1-indexed externally via Lines[line-1]).
	Lines    []string
	Headings []DocHeading // DOCX H1-H3 table of contents

	// PDF per-page extracted text (1-indexed externally via PDFPages[page-1]).
	PDFPages         []string
	PDFTotalPages    int
	PDFEncrypted     bool
	PDFSuspectedScan bool
	PDFParseWarning  string

	// XLSX sheets in workbook order.
	Sheets []XLSXSheet

	// PPTX slides in presentation playback order (p:sldIdLst).
	Slides []PPTXSlide
}

// BuildDocCacheKey constructs a four-tuple tenant/bot/attachment/content-hash key
// preventing any cross-tenant or cross-bot cache leakage.
func BuildDocCacheKey(userID, botID, attachmentID, sha256Hex string) string {
	return fmt.Sprintf("%s:%s:%s:%s", userID, botID, attachmentID, sha256Hex)
}

type docCacheEntry struct {
	key       string
	doc       *ParsedDocument
	sizeBytes int64
	expiresAt time.Time
}

// ParsedDocCache is a concurrency-safe, bounded in-process LRU cache for parsed document indices.
// It never writes to /tmp or external Redis/Valkey stores.
type ParsedDocCache struct {
	mu            sync.Mutex
	maxTotalBytes int64
	maxEntryBytes int64
	ttl           time.Duration
	totalBytes    int64
	ll            *list.List
	items         map[string]*list.Element
	nowFn         func() time.Time
}

// NewParsedDocCache creates a bounded in-process LRU cache with optional overrides.
func NewParsedDocCache(maxTotalBytes, maxEntryBytes int64, ttl time.Duration) *ParsedDocCache {
	if maxTotalBytes <= 0 {
		maxTotalBytes = DefaultDocCacheMaxTotalBytes
	}
	if maxEntryBytes <= 0 {
		maxEntryBytes = DefaultDocCacheMaxEntryBytes
	}
	if maxEntryBytes > maxTotalBytes {
		maxEntryBytes = maxTotalBytes
	}
	if ttl <= 0 {
		ttl = DefaultDocCacheTTL
	}
	return &ParsedDocCache{
		maxTotalBytes: maxTotalBytes,
		maxEntryBytes: maxEntryBytes,
		ttl:           ttl,
		ll:            list.New(),
		items:         make(map[string]*list.Element),
		nowFn:         time.Now,
	}
}

// SetNowFunc overrides the clock for deterministic unit testing.
func (c *ParsedDocCache) SetNowFunc(fn func() time.Time) {
	if c == nil {
		return
	}
	c.mu.Lock()
	if fn == nil {
		c.nowFn = time.Now
	} else {
		c.nowFn = fn
	}
	c.mu.Unlock()
}

func (c *ParsedDocCache) now() time.Time {
	if c.nowFn != nil {
		return c.nowFn()
	}
	return time.Now()
}

// Get retrieves a non-expired parsed document and promotes it to MRU position.
func (c *ParsedDocCache) Get(key string) (*ParsedDocument, bool) {
	if c == nil || key == "" {
		return nil, false
	}
	c.mu.Lock()
	defer c.mu.Unlock()

	elem, ok := c.items[key]
	if !ok {
		return nil, false
	}
	entry := elem.Value.(*docCacheEntry)
	if !c.now().Before(entry.expiresAt) {
		c.removeElementLocked(elem)
		return nil, false
	}
	c.ll.MoveToFront(elem)
	return entry.doc, true
}

// Put stores a parsed document if its estimated size fits within maxEntryBytes.
// Oversized entries are not cached (returning false) so they are discarded immediately after use.
func (c *ParsedDocCache) Put(key string, doc *ParsedDocument) bool {
	if c == nil || key == "" || doc == nil {
		return false
	}
	size := doc.EstimatedBytes
	if size <= 0 {
		size = estimateParsedDocBytes(doc)
		doc.EstimatedBytes = size
	}

	c.mu.Lock()
	defer c.mu.Unlock()

	if existing, ok := c.items[key]; ok {
		c.removeElementLocked(existing)
	}
	if size <= 0 || size > c.maxEntryBytes {
		return false
	}

	now := c.now()
	c.evictExpiredLocked(now)

	for c.totalBytes+size > c.maxTotalBytes && c.ll.Len() > 0 {
		c.removeElementLocked(c.ll.Back())
	}
	if c.totalBytes+size > c.maxTotalBytes {
		return false
	}

	entry := &docCacheEntry{
		key:       key,
		doc:       doc,
		sizeBytes: size,
		expiresAt: now.Add(c.ttl),
	}
	elem := c.ll.PushFront(entry)
	c.items[key] = elem
	c.totalBytes += size
	return true
}

// Delete removes an entry from the cache.
func (c *ParsedDocCache) Delete(key string) {
	if c == nil || key == "" {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if elem, ok := c.items[key]; ok {
		c.removeElementLocked(elem)
	}
}

// Len returns the number of entries currently stored in the cache.
func (c *ParsedDocCache) Len() int {
	if c == nil {
		return 0
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.ll.Len()
}

// TotalBytes returns the estimated memory footprint of cached entries in bytes.
func (c *ParsedDocCache) TotalBytes() int64 {
	if c == nil {
		return 0
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.totalBytes
}

func (c *ParsedDocCache) evictExpiredLocked(now time.Time) {
	for elem := c.ll.Back(); elem != nil; {
		prev := elem.Prev()
		entry := elem.Value.(*docCacheEntry)
		if !now.Before(entry.expiresAt) {
			c.removeElementLocked(elem)
		}
		elem = prev
	}
}

func (c *ParsedDocCache) removeElementLocked(elem *list.Element) {
	if elem == nil {
		return
	}
	entry := elem.Value.(*docCacheEntry)
	delete(c.items, entry.key)
	c.ll.Remove(elem)
	c.totalBytes -= entry.sizeBytes
	if c.totalBytes < 0 {
		c.totalBytes = 0
	}
}

func estimateParsedDocBytes(doc *ParsedDocument) int64 {
	if doc == nil {
		return 0
	}
	var total int64 = 256 + int64(len(doc.Filename)+len(doc.Encoding)+len(doc.PDFParseWarning))
	for _, line := range doc.Lines {
		total += int64(len(line)) + 16
	}
	for _, h := range doc.Headings {
		total += int64(len(h.Title)) + 32
	}
	for _, page := range doc.PDFPages {
		total += int64(len(page)) + 16
	}
	for _, sh := range doc.Sheets {
		total += int64(len(sh.Name)) + 64
		for _, row := range sh.Rows {
			total += 32
			for _, cell := range row.Cells {
				total += int64(len(cell)) + 16
			}
		}
	}
	for _, sl := range doc.Slides {
		total += int64(len(sl.Title)) + 64
		for _, line := range sl.BodyLines {
			total += int64(len(line)) + 16
		}
		for _, line := range sl.NotesLines {
			total += int64(len(line)) + 16
		}
	}
	return total
}
