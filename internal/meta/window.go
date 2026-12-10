// SPDX-License-Identifier: EUPL-1.2

package meta

// Window is a page of a list: its number from 1, and how many rows a page holds.
type Window struct {
	Page int
	Size int
}

// Pages counts the pages total rows fill, one at least so an empty list still has its page; a size below one
// counts as one.
func (w Window) Pages(
	total int,
) int {
	size := max(w.Size, 1)
	return max(1, (total+size-1)/size)
}

// Fit moves the window onto a page that exists for total rows: the first one before it, the last one after. A
// size below one becomes one.
func (w Window) Fit(
	total int,
) Window {
	w.Size = max(w.Size, 1)
	w.Page = min(max(w.Page, 1), w.Pages(total))
	return w
}

// Offset counts the rows before the window.
func (w Window) Offset() int {
	return (w.Page - 1) * w.Size
}

// Page is a window of a list: the rows it covers, the window fitted to the list, and how many rows the list
// holds in all.
type Page[T any] struct {
	Rows   []T
	Window Window
	Total  int
}

// Slice cuts the page of items the window covers once fitted to them.
func Slice[T any](
	items []T,
	w Window,
) Page[T] {
	w = w.Fit(len(items))
	from := w.Offset()
	return Page[T]{Rows: items[from:min(from+w.Size, len(items))], Window: w, Total: len(items)}
}
