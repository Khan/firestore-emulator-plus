package emulator

import (
	"strings"
	"testing"
)

func TestPrefixWriterSingleLine(t *testing.T) {
	var buf strings.Builder
	pw := &prefixWriter{prefix: "pre: ", w: &buf}
	pw.Write([]byte("hello\n"))
	if got := buf.String(); got != "pre: hello\n" {
		t.Errorf("got %q, want %q", got, "pre: hello\n")
	}
}

func TestPrefixWriterMultipleLines(t *testing.T) {
	var buf strings.Builder
	pw := &prefixWriter{prefix: "pre: ", w: &buf}
	pw.Write([]byte("line1\nline2\n"))
	want := "pre: line1\npre: line2\n"
	if got := buf.String(); got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestPrefixWriterBuffering(t *testing.T) {
	var buf strings.Builder
	pw := &prefixWriter{prefix: "pre: ", w: &buf}
	pw.Write([]byte("hel"))
	if buf.Len() != 0 {
		t.Error("expected no output before newline arrives")
	}
	pw.Write([]byte("lo\n"))
	if got := buf.String(); got != "pre: hello\n" {
		t.Errorf("got %q, want %q", got, "pre: hello\n")
	}
}

func TestPrefixWriterNoTrailingNewline(t *testing.T) {
	var buf strings.Builder
	pw := &prefixWriter{prefix: "pre: ", w: &buf}
	pw.Write([]byte("no newline"))
	if buf.Len() != 0 {
		t.Error("expected no output for content without a trailing newline")
	}
}
