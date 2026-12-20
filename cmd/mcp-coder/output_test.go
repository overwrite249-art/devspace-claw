package main

import (
	"bytes"
	"os"
	"strings"
	"testing"
)

// captureStdout runs fn with os.Stdout replaced by a pipe.
func captureStdout(t *testing.T, fn func()) string {
	t.Helper()
	original := os.Stdout
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stdout = writer
	defer func() { os.Stdout = original }()

	fn()

	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	os.Stdout = original
	var out bytes.Buffer
	if _, err := out.ReadFrom(reader); err != nil {
		t.Fatal(err)
	}
	_ = reader.Close()
	return out.String()
}

func TestHelpAndDoctorArePlainWhenPiped(t *testing.T) {
	useTempConfig(t)

	help := captureStdout(t, printHelp)
	for _, want := range []string{"MCP_CODER", "mcp-coder", "Commands"} {
		if !strings.Contains(help, want) {
			t.Fatalf("help lacks %q:\n%s", want, help)
		}
	}

	if strings.Contains(help, "init") || strings.Contains(help, "config edit") {
		t.Fatalf("help still lists a removed command:\n%s", help)
	}

	doctor := captureStdout(t, func() { runDoctor() })
	if !strings.Contains(doctor, "MCP_CODER doctor") {
		t.Fatalf("doctor output has no title:\n%s", doctor)
	}

	for name, text := range map[string]string{"help": help, "doctor": doctor} {
		if strings.Contains(text, "\x1b") {
			t.Fatalf("%s output contains escape codes when piped: %q", name, text)
		}
	}
}

func TestRemovedSettingsAreGone(t *testing.T) {
	keys := strings.Join(settingKeys(), " ")
	for _, gone := range []string{"lang", "toolNaming", "skillPaths", "widgets", "allowedHosts", "worktreeRoot", "agentDir"} {
		if strings.Contains(keys, gone) {
			t.Fatalf("setting %q should have been removed, keys: %s", gone, keys)
		}
	}
	setting, ok := findSetting("skills")
	if !ok {
		t.Fatal("the skills setting must remain")
	}
	if _, err := parseBool("yes"); err != nil || setting.key != "skills" {
		t.Fatalf("skills should be a boolean setting: %v", err)
	}
}

func TestRemovedCommandsAreRefused(t *testing.T) {
	useTempConfig(t)
	var out bytes.Buffer
	if code := runConfig([]string{"edit"}, strings.NewReader(""), &out, &out); code != 2 {
		t.Fatalf("config edit exited %d, want 2 (unknown command)", code)
	}
}
