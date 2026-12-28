package worker

import (
	"github.com/eloxt/fairy/server/internal/summaryutil"
	"github.com/eloxt/fairy/shared/protocol"
)

const (
	MaxExtractedIdentifiers   = summaryutil.MaxExtractedIdentifiers
	MaxAppendedSummaryHandles = summaryutil.MaxAppendedSummaryHandles
)

// ExtractIdentifiers delegates to summaryutil.ExtractIdentifiers so worker,
// preheat, and carryover fallback share one deterministic anchor extractor.
func ExtractIdentifiers(text string) []string {
	return summaryutil.ExtractIdentifiers(text)
}

// FormatIdentifiersBlock delegates to summaryutil.FormatIdentifiersBlock.
func FormatIdentifiersBlock(ids []string) string {
	return summaryutil.FormatIdentifiersBlock(ids)
}

// EnsureIdentifiersInSummary delegates to summaryutil.EnsureIdentifiersInSummary.
func EnsureIdentifiersInSummary(summary string, ids []string) string {
	return summaryutil.EnsureIdentifiersInSummary(summary, ids)
}

// FormatActiveTodosBlock delegates to summaryutil.FormatActiveTodosBlock.
func FormatActiveTodosBlock(todos []protocol.TodoItemDTO) string {
	return summaryutil.FormatActiveTodosBlock(toSummaryTodoItems(todos))
}

// EnsureActiveTodosInSummary delegates to summaryutil.EnsureActiveTodosInSummary.
func EnsureActiveTodosInSummary(summary string, todos []protocol.TodoItemDTO) string {
	return summaryutil.EnsureActiveTodosInSummary(summary, toSummaryTodoItems(todos))
}

func toSummaryTodoItems(todos []protocol.TodoItemDTO) []summaryutil.TodoItem {
	if len(todos) == 0 {
		return nil
	}
	out := make([]summaryutil.TodoItem, len(todos))
	for i, item := range todos {
		out[i] = summaryutil.TodoItem{
			Status: string(item.Status),
			Title:  item.Title,
		}
	}
	return out
}
