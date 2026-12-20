//go:build !linux

package tools

// processStart cannot be read here: a group whose leader is alive is then
// left alone by the sweep (stopGroupLeft).
func processStart(int) (string, bool) { return "", false }
