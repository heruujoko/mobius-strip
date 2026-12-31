package driver

import (
	"bufio"
	"io"
	"strings"
	"testing"
)

func TestReadStreamLineAtLimit(t *testing.T) {
	r := bufio.NewReader(strings.NewReader(strings.Repeat("x", maxStreamLineBytes) + "\n"))
	line, oversized, err := readStreamLine(r)
	if err != nil || oversized || len(line) != maxStreamLineBytes || cap(line) > maxStreamLineBytes {
		t.Fatalf("len=%d cap=%d oversized=%v err=%v", len(line), cap(line), oversized, err)
	}
}

func TestReadStreamLineBounded(t *testing.T) {
	r := bufio.NewReader(io.MultiReader(strings.NewReader(strings.Repeat("x", 20*1024*1024)), strings.NewReader("\nvalid\n")))
	line, oversized, err := readStreamLine(r)
	if err != nil || !oversized || len(line) != 0 || cap(line) > maxStreamLineBytes {
		t.Fatalf("oversized line: len=%d cap=%d oversized=%v err=%v", len(line), cap(line), oversized, err)
	}
	line, oversized, err = readStreamLine(r)
	if err != nil || oversized || string(line) != "valid" {
		t.Fatalf("next line: %q %v %v", line, oversized, err)
	}
}
