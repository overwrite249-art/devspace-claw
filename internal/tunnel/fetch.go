// Package tunnel finds, and when asked fetches, the agents that publish the
// local server on the internet.
package tunnel

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"time"
)

const (
	// downloadTimeout bounds the whole fetch. The agent is one binary of a few
	// tens of megabytes, so a slow minute is fine and a hung hour is not.
	downloadTimeout = 3 * time.Minute
	// maxArchiveBytes caps what a download may expand to, so a wrong URL or a
	// hostile mirror cannot fill the disk.
	maxArchiveBytes = 200 << 20
)

// ToolsDir is where the server keeps downloaded helpers: beside the executable,
// so a portable install stays portable.
func ToolsDir() string {
	if exe, err := os.Executable(); err == nil {
		return filepath.Join(filepath.Dir(exe), "tools")
	}
	if wd, err := os.Getwd(); err == nil {
		return filepath.Join(wd, "tools")
	}
	return "tools"
}

// searchDirs lists where a connector that came with the server may sit: the
// executable's own folder and its tools/ subfolder, where EnsureCloudflared
// downloads one. Nothing above it and not the working directory: those are
// often a project an agent can write to, and a cloudflared planted there would
// run with the server's rights on the next tunnel start. Anything else must be
// on PATH, which the user controls.
func searchDirs() []string {
	exe, err := os.Executable()
	if err != nil {
		return nil
	}
	return searchDirsFor(exe)
}

func searchDirsFor(exe string) []string {
	if exe == "" {
		return nil
	}
	dir := filepath.Dir(filepath.Clean(exe))
	return []string{filepath.Join(dir, "tools"), dir}
}

// Fetcher retrieves an archive. It is injected so tests never reach the network.
type Fetcher func(url string) (io.ReadCloser, error)

// writeExecutable lands a downloaded program in one atomic step, so an
// interrupted install cannot leave a half-written binary that looks usable. The
// temporary file is named after its target, so a failed install is traceable to
// the program it was for.
func writeExecutable(content io.Reader, target string) error {
	temp, err := os.CreateTemp(filepath.Dir(target), filepath.Base(target)+"-*")
	if err != nil {
		return err
	}
	tempName := temp.Name()

	written, err := io.Copy(temp, io.LimitReader(content, maxArchiveBytes))
	if err == nil {
		err = temp.Sync()
	}
	if closeErr := temp.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		_ = os.Remove(tempName)
		return fmt.Errorf("write agent: %w", err)
	}
	if written == 0 {
		_ = os.Remove(tempName)
		return errors.New("the agent in the archive was empty")
	}
	if err := os.Chmod(tempName, 0o755); err != nil {
		_ = os.Remove(tempName)
		return err
	}
	if err := os.Rename(tempName, target); err != nil {
		_ = os.Remove(tempName)
		return fmt.Errorf("install agent: %w", err)
	}
	return nil
}

func httpFetch(downloadURL string) (io.ReadCloser, error) {
	client := &http.Client{Timeout: downloadTimeout}
	response, err := client.Get(downloadURL)
	if err != nil {
		return nil, err
	}
	if response.StatusCode != http.StatusOK {
		_ = response.Body.Close()
		return nil, fmt.Errorf("the server answered %s", response.Status)
	}
	return response.Body, nil
}

func isFile(candidate string) bool {
	info, err := os.Stat(candidate)
	return err == nil && !info.IsDir()
}
