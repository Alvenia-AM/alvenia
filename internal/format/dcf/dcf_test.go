// SPDX-License-Identifier: EUPL-1.2

package dcf

import (
	"bytes"
	"errors"
	"slices"
	"strings"
	"testing"
)

const packages = "Package: a5R\nVersion: 1.0.0\nImports: cli, rlang (>= 1.1.0), wk (>=\n        0.9.0)\nLicense: Apache License (>= 2)\n\n" +
	"# a comment\nPackage: aae.pop\r\nVersion: 0.2.0\r\n"

func TestParseKeepsFieldsInOrderAndValuesOverSeveralLines(t *testing.T) {
	got, err := Parse(strings.NewReader(packages))
	if err != nil {
		t.Fatal(err)
	}
	want := []Paragraph{
		{{"Package", "a5R"}, {"Version", "1.0.0"}, {"Imports", "cli, rlang (>= 1.1.0), wk (>=\n        0.9.0)"}, {"License", "Apache License (>= 2)"}},
		{{"Package", "aae.pop"}, {"Version", "0.2.0"}},
	}
	if len(got) != len(want) || !slices.Equal(got[0], want[0]) || !slices.Equal(got[1], want[1]) {
		t.Errorf("Parse = %q, want %q", got, want)
	}
	if got[0].Get("version") != "1.0.0" || got[0].Get("Missing") != "" {
		t.Errorf("Get = %q, %q; want the version without regard to case, and nothing for a missing field", got[0].Get("version"), got[0].Get("Missing"))
	}
}

func TestParseReadsAFieldOfManyLines(t *testing.T) {
	// 200 000 lines: appended line by line, the value would be copied 200 000 times.
	lines := make([]string, 200_000)
	for i := range lines {
		lines[i] = " file" + strings.Repeat("x", 20)
	}
	got, err := Parse(strings.NewReader("Collate: first\n" + strings.Join(lines, "\n") + "\nNext: done\n"))
	if err != nil || len(got) != 1 || got[0].Get("Collate") != "first\n"+strings.Join(lines, "\n") || got[0].Get("Next") != "done" {
		t.Errorf("Parse of a long field = %d paragraphs, %v", len(got), err)
	}
}

func TestWriteThenParseGivesTheSameParagraphs(t *testing.T) {
	first, err := Parse(strings.NewReader(packages))
	if err != nil {
		t.Fatal(err)
	}
	var b bytes.Buffer
	if err := Write(&b, first); err != nil {
		t.Fatal(err)
	}
	again, err := Parse(&b)
	if err != nil || len(again) != 2 || !slices.Equal(again[0], first[0]) || !slices.Equal(again[1], first[1]) {
		t.Errorf("round trip = %q, %v; want %q", again, err, first)
	}
}

func TestParseRefusesWhatIsNotAField(t *testing.T) {
	for name, text := range map[string]string{
		"no colon":           "Package a\n",
		"no name":            ": a\n",
		"spaced name":        "The Package: a\n",
		"continuation first": "  a\n",
		"line too long":      "Package: " + strings.Repeat("a", 2<<20) + "\n",
	} {
		if p, err := Parse(strings.NewReader(text)); err == nil {
			t.Errorf("%s: parsed as %q", name, p)
		}
	}
}

type failingWriter struct{}

func (failingWriter) Write(
	[]byte,
) (int, error) {
	return 0, errors.New("closed")
}

func TestARefusedFieldLeavesNothingWritten(t *testing.T) {
	var b bytes.Buffer
	long := Paragraph{{Name: "Description", Value: strings.Repeat("x", 8<<10)}}
	if err := Write(&b, []Paragraph{long, {{Name: "Bad:Name", Value: "x"}}}); err == nil || b.Len() != 0 {
		t.Errorf("Write = %v, %d bytes written; want an error and nothing written", err, b.Len())
	}
}

func TestWriteReportsAFailingWriter(t *testing.T) {
	if err := Write(failingWriter{}, []Paragraph{{{"Package", "a"}}}); err == nil {
		t.Error("Write to a failing writer reported no error")
	}
}

func TestWriteRefusesAFieldThatWouldNotReadBack(t *testing.T) {
	for name, f := range map[string]Field{
		"no name":            {"", "a"},
		"colon in the name":  {"Pack:age", "a"},
		"space in the name":  {"The Package", "a"},
		"a line unindented":  {"Description", "first\nPackage: injected"},
		"a blank line":       {"Description", "first\n\nnext"},
		"whitespace on line": {"Description", "first\n   \n next"},
		"a comment name":     {"#Package", "a"},
		"ends a line":        {"Description", "first\n"},
		"blank first line":   {"Description", " first"},
		"carriage return":    {"Description", "first\r"},
		"a later return":     {"Description", "first\n next\r"},
		"a line too long":    {"Description", "first\n " + strings.Repeat("x", maxLine)},
	} {
		var b bytes.Buffer
		if err := Write(&b, []Paragraph{{f}}); err == nil {
			t.Errorf("%s: written as %q", name, b.String())
		}
	}
}

func TestWriteLeavesNoSpaceAfterAnEmptyFirstLine(t *testing.T) {
	var b bytes.Buffer
	if err := Write(&b, []Paragraph{{{"Description", "\n  A package."}, {"Note", ""}}}); err != nil {
		t.Fatal(err)
	}
	if b.String() != "Description:\n  A package.\nNote:\n\n" {
		t.Errorf("Write = %q", b.String())
	}
}
