package main

import (
	"os"
	"testing"
)

// TestMain keeps every test of the command line off the desktop it runs on:
// a test that reaches the browser opener fails at once, where the real one
// opened tabs on the developer's screen.
func TestMain(m *testing.M) {
	openBrowser = func(url string) error {
		panic("a test reached the browser opener for " + url)
	}
	os.Exit(m.Run())
}
