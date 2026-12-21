package main

import (
	"os"
	"testing"
)

// TestPageIsUpToDate guards the committed page: the parts in src are the source, so
// a page that no longer matches them is a page nobody regenerated.
func TestPageIsUpToDate(t *testing.T) {
	t.Parallel()

	// The generator runs from static/, the test from here.
	want, err := assemble("../src")
	if err != nil {
		t.Fatalf("assembling the page: %v", err)
	}
	got, err := os.ReadFile("../index.html")
	if err != nil {
		t.Fatalf("reading index.html: %v", err)
	}
	if string(got) != string(want) {
		t.Fatal("index.html is stale: run go generate ./... in internal/httpsrv")
	}
}
