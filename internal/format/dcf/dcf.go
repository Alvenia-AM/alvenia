// SPDX-License-Identifier: EUPL-1.2

// Package dcf reads and writes the Debian control format: paragraphs of "Name: value" fields, a value going on
// over the lines that start with a space or a tab, paragraphs parted by a blank line. R's DESCRIPTION and
// PACKAGES files are written in it, as APT's indexes and package control files are.
package dcf

import (
	"bufio"
	"fmt"
	"io"
	"strings"
)

// maxLine is the longest line Parse reads, and Write writes.
const maxLine = 1 << 20

// Field is one field of a paragraph; a value over several lines keeps its line breaks and their indentation.
type Field struct {
	Name  string
	Value string
}

// Paragraph is the fields of one record, in order.
type Paragraph []Field

// Get returns the value of the field name, compared as DCF compares field names, without case; "" when absent.
func (p Paragraph) Get(
	name string,
) string {
	for _, f := range p {
		if strings.EqualFold(f.Name, name) {
			return f.Value
		}
	}
	return ""
}

// Parse reads the paragraphs of r; a comment line, starting with #, is skipped.
func Parse(
	r io.Reader,
) ([]Paragraph, error) {
	var paragraphs []Paragraph
	var current Paragraph
	// The lines of the field being read, joined once it ends: appending to its value line by line would cost
	// the square of a long field.
	var value []string
	endField := func() {
		if len(value) > 0 {
			current[len(current)-1].Value = strings.Join(value, "\n")
			value = nil
		}
	}
	endParagraph := func() {
		endField()
		if len(current) > 0 {
			paragraphs = append(paragraphs, current)
			current = nil
		}
	}
	lines := bufio.NewScanner(r)
	lines.Buffer(make([]byte, 64<<10), maxLine)
	number := 0
	for lines.Scan() {
		number++
		line := strings.TrimRight(lines.Text(), "\r")
		switch {
		case strings.TrimSpace(line) == "":
			endParagraph()
		case strings.HasPrefix(line, "#"):
		case line[0] == ' ' || line[0] == '\t':
			if len(current) == 0 {
				return nil, fmt.Errorf("line %d: a continuation line without a field", number)
			}
			value = append(value, line)
		default:
			name, first, ok := strings.Cut(line, ":")
			if !ok || name == "" || strings.ContainsAny(name, " \t") {
				return nil, fmt.Errorf("line %d: not a field", number)
			}
			endField()
			current = append(current, Field{Name: name})
			value = []string{strings.TrimSpace(first)}
		}
	}
	if err := lines.Err(); err != nil {
		return nil, fmt.Errorf("line %d: %w", number+1, err)
	}
	endParagraph()
	return paragraphs, nil
}

// Write writes the paragraphs, each followed by a blank line. It refuses a field that would not read back as
// itself: a name with a colon or a space, a value with a line not indented, which would start a field of its own.
func Write(
	w io.Writer,
	paragraphs []Paragraph,
) error {
	// Checked whole first, so a refused field leaves nothing half written.
	for _, p := range paragraphs {
		for _, f := range p {
			if err := f.check(); err != nil {
				return err
			}
		}
	}
	out := bufio.NewWriter(w)
	for _, p := range paragraphs {
		for _, f := range p {
			line := f.Name + ":"
			if f.Value != "" && !strings.HasPrefix(f.Value, "\n") {
				line += " "
			}
			_, _ = out.WriteString(line + f.Value + "\n")
		}
		_, _ = out.WriteString("\n")
	}
	return out.Flush()
}

// check reports a field that would not read back as itself.
func (f Field) check() error {
	// A name starting with # would read as a comment.
	if f.Name == "" || strings.ContainsAny(f.Name, ": \t\r\n") || strings.HasPrefix(f.Name, "#") {
		return fmt.Errorf("invalid field name %q", f.Name)
	}
	// Parse trims the first line and ends a value at its last line: neither may be lost on the way back.
	firstLine, _, _ := strings.Cut(f.Value, "\n")
	if firstLine != strings.TrimSpace(firstLine) || strings.HasSuffix(f.Value, "\n") || strings.Contains(f.Value, "\r") {
		return fmt.Errorf("field %s: its value would not read back as itself", f.Name)
	}
	first := true
	for line := range strings.Lines(f.Name + ": " + f.Value) {
		if len(line) >= maxLine {
			return fmt.Errorf("field %s: a line is longer than %d MiB", f.Name, maxLine>>20)
		}
		if first {
			first = false
			continue
		}
		if strings.TrimSpace(line) == "" || (line[0] != ' ' && line[0] != '\t') {
			return fmt.Errorf("field %s: a line of its value is not indented", f.Name)
		}
	}
	return nil
}
