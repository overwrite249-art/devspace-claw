package tools

import (
	"fmt"
	"runtime"
	"strings"

	"mcp_coder/internal/workspace"
)

// resolveWorkspacePath is the native tools' defence in depth. Server handlers
// validate most paths too, but tools are also called directly from tests and
// can be registered elsewhere. Keeping the check here ensures batch entries,
// search scopes, and shell working directories cannot bypass containment.
func resolveWorkspacePath(wsRoot, requested string) (string, error) {
	path := strings.TrimSpace(requested)
	if path == "" {
		path = "."
	}
	if err := checkPathSyntax(path); err != nil {
		return "", err
	}
	resolved, err := workspace.ResolvePath(path, wsRoot, []string{wsRoot})
	if err != nil {
		return "", fmt.Errorf("path %s is outside the workspace root or resolves outside it: %w", requested, err)
	}
	return resolved, nil
}

// resolveEntryPath is resolveWorkspacePath for tools that create, change or
// move one file or directory. Those need a real name: an empty path or "."
// would otherwise point at the workspace root itself and fail with a baffling
// rename error.
func resolveEntryPath(wsRoot, requested string) (string, error) {
	if strings.TrimSpace(requested) == "" {
		return "", fmt.Errorf("path is required")
	}
	abs, err := resolveWorkspacePath(wsRoot, requested)
	if err != nil {
		return "", err
	}
	if samePath(abs, wsRoot) {
		return "", fmt.Errorf("path %q is the workspace root; name a file or directory inside it", requested)
	}
	return abs, nil
}

// windowsDeviceNames cannot be used as a file name on Windows, with or without
// an extension: opening them talks to a device instead of the disk.
var windowsDeviceNames = map[string]bool{
	"CON": true, "PRN": true, "AUX": true, "NUL": true,
	"COM1": true, "COM2": true, "COM3": true, "COM4": true, "COM5": true,
	"COM6": true, "COM7": true, "COM8": true, "COM9": true,
	"LPT1": true, "LPT2": true, "LPT3": true, "LPT4": true, "LPT5": true,
	"LPT6": true, "LPT7": true, "LPT8": true, "LPT9": true,
}

// checkPathSyntax rejects names that would otherwise fail deep inside the
// filesystem with an unhelpful error, or worse, quietly mean something else.
func checkPathSyntax(path string) error {
	if strings.ContainsRune(path, 0) {
		return fmt.Errorf("path contains a NUL byte")
	}
	if runtime.GOOS != "windows" {
		return nil
	}
	return checkWindowsPath(path)
}

func checkWindowsPath(path string) error {
	segments := strings.FieldsFunc(path, func(r rune) bool { return r == '/' || r == 0x5c })
	for i, segment := range segments {
		switch {
		case segment == "." || segment == ".." || segment == "~":
			continue
		case i == 0 && len(segment) == 2 && segment[1] == ':':
			continue // drive letter
		}
		if strings.ContainsAny(segment, "<>:\"|?*") {
			return fmt.Errorf("path %q: %q has a character Windows does not allow in file names (one of < > : \" | ? *); alternate data streams are not supported", path, segment)
		}
		for _, r := range segment {
			if r < 0x20 {
				return fmt.Errorf("path %q: %q contains a control character", path, segment)
			}
		}
		if strings.HasSuffix(segment, ".") || strings.HasSuffix(segment, " ") {
			return fmt.Errorf("path %q: %q ends in a dot or space, which Windows silently strips, so it would name a different file", path, segment)
		}
		stem, _, _ := strings.Cut(segment, ".")
		if windowsDeviceNames[strings.ToUpper(strings.TrimRight(stem, " "))] {
			return fmt.Errorf("path %q: %q is a reserved Windows device name", path, segment)
		}
	}
	return nil
}
