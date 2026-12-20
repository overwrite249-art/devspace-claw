package chat

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"image"
	_ "image/gif" // decoders for DecodeConfig
	_ "image/jpeg"
	_ "image/png"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

// The user can show the agent an image: the page uploads it first (SaveImage),
// then sends a message naming it. Images live beside the log, one file each,
// named by their content, so the same screenshot sent twice is kept once.
// They go with the messages that showed them (Clear), and when the log is
// compacted, once no kept message names them; an upload no message names yet
// is given an hour (uploadGrace) for the message that will.

const (
	// MaxImage bounds one image. The page scales big ones down before sending.
	MaxImage = 6 << 20
	// MaxImages bounds the images of one message.
	MaxImages = 6
	// imagesDir is the folder beside the log.
	imagesDir = "images"
	// uploadGrace is how long an upload waits for the message that shows
	// it: the page uploads an image when it is pasted, and the user may
	// write a while before sending, across a restart that compacts the log.
	uploadGrace = time.Hour
)

// Image is an image a message carries.
type Image struct {
	Name   string `json:"name"`
	Type   string `json:"type"`
	Bytes  int64  `json:"bytes"`
	Width  int    `json:"width,omitempty"`
	Height int    `json:"height,omitempty"`
}

// imageName is what SaveImage names files: 24 hex digits and the type.
var imageName = regexp.MustCompile(`^[0-9a-f]{24}\.(png|jpg|gif)$`)

var imageTypes = map[string]string{"image/png": ".png", "image/jpeg": ".jpg", "image/gif": ".gif"}

// ErrNoImage is returned for a name no saved image has.
var ErrNoImage = errors.New("no such image")

func (s *Store) imagesPath() string { return filepath.Join(filepath.Dir(s.path), imagesDir) }

// SaveImage keeps an image (PNG, JPEG or GIF) and describes it. Saving the
// same bytes again returns the same name.
func (s *Store) SaveImage(data []byte) (Image, error) {
	if len(data) == 0 {
		return Image{}, errors.New("the image is empty")
	}
	if len(data) > MaxImage {
		return Image{}, fmt.Errorf("the image is %d bytes; the limit is %d", len(data), MaxImage)
	}
	kind := http.DetectContentType(data)
	ext, ok := imageTypes[kind]
	if !ok {
		return Image{}, fmt.Errorf("not a PNG, JPEG or GIF image (%s)", kind)
	}
	config, _, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		return Image{}, fmt.Errorf("unreadable image: %w", err)
	}
	sum := sha256.Sum256(data)
	img := Image{Name: hex.EncodeToString(sum[:12]) + ext, Type: kind, Bytes: int64(len(data)), Width: config.Width, Height: config.Height}

	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return Image{}, ErrClosed
	}
	dir := s.imagesPath()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return Image{}, fmt.Errorf("create the image folder: %w", err)
	}
	path := filepath.Join(dir, img.Name)
	// An upload waits for its message from now (uploadGrace), also one
	// pasted again.
	now := s.now()
	if _, err := os.Stat(path); err == nil {
		_ = os.Chtimes(path, now, now)
		return img, nil
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return Image{}, fmt.Errorf("save the image: %w", err)
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return Image{}, fmt.Errorf("save the image: %w", err)
	}
	_ = os.Chtimes(path, now, now)
	return img, nil
}

// ImagePath is where a saved image is on disk, for a client that can open
// files but not see image content.
func (s *Store) ImagePath(name string) string {
	return filepath.Join(s.imagesPath(), filepath.Base(name))
}

// ImageData reads a saved image and its type.
func (s *Store) ImageData(name string) ([]byte, string, error) {
	if !imageName.MatchString(name) {
		return nil, "", ErrNoImage
	}
	data, err := os.ReadFile(filepath.Join(s.imagesPath(), name))
	if errors.Is(err, os.ErrNotExist) {
		return nil, "", ErrNoImage
	}
	if err != nil {
		return nil, "", err
	}
	return data, http.DetectContentType(data), nil
}

// imagesFor describes saved images by name, for a message about to be
// posted. The caller holds the lock.
func (s *Store) imagesFor(names []string) ([]Image, error) {
	if len(names) > MaxImages {
		return nil, fmt.Errorf("%d images; a message carries at most %d", len(names), MaxImages)
	}
	var out []Image
	for _, name := range names {
		name = strings.TrimSpace(name)
		if !imageName.MatchString(name) {
			return nil, fmt.Errorf("%w: %q", ErrNoImage, name)
		}
		path := filepath.Join(s.imagesPath(), name)
		f, err := os.Open(path)
		if err != nil {
			return nil, fmt.Errorf("%w: %q", ErrNoImage, name)
		}
		config, _, decodeErr := image.DecodeConfig(f)
		info, statErr := f.Stat()
		_ = f.Close()
		if decodeErr != nil || statErr != nil {
			return nil, fmt.Errorf("%w: %q is unreadable", ErrNoImage, name)
		}
		kind := "image/png"
		for t, ext := range imageTypes {
			if strings.HasSuffix(name, ext) {
				kind = t
			}
		}
		out = append(out, Image{Name: name, Type: kind, Bytes: info.Size(), Width: config.Width, Height: config.Height})
	}
	return out, nil
}

// pruneImagesLocked deletes the images no kept message names, but not an
// upload younger than uploadGrace: its message may not be sent yet. The
// caller holds the lock, right after a compaction, when memory and file
// agree.
func (s *Store) pruneImagesLocked() {
	entries, err := os.ReadDir(s.imagesPath())
	if err != nil {
		return
	}
	kept := map[string]bool{}
	for _, m := range s.msgs {
		for _, img := range m.Images {
			kept[img.Name] = true
		}
	}
	now := s.now()
	for _, entry := range entries {
		if kept[entry.Name()] {
			continue
		}
		if info, err := entry.Info(); err == nil && now.Sub(info.ModTime()) < uploadGrace {
			continue
		}
		_ = os.Remove(filepath.Join(s.imagesPath(), entry.Name()))
	}
}

// dropImagesLocked deletes the images msgs showed that no kept message
// names: they go with the messages, however young, unless pasted again since
// the last of them (SaveImage touched the file then): that upload waits for
// its own message. The caller holds the lock.
func (s *Store) dropImagesLocked(msgs []Message) {
	kept := map[string]bool{}
	for _, m := range s.msgs {
		for _, img := range m.Images {
			kept[img.Name] = true
		}
	}
	shown := map[string]time.Time{}
	for _, m := range msgs {
		for _, img := range m.Images {
			if !kept[img.Name] && m.At.After(shown[img.Name]) {
				shown[img.Name] = m.At
			}
		}
	}
	for name, at := range shown {
		path := filepath.Join(s.imagesPath(), filepath.Base(name))
		// A second's slack: the upload a message was sent with is touched
		// just before the message's time, rounded to the millisecond.
		if info, err := os.Stat(path); err == nil && info.ModTime().After(at.Add(time.Second)) {
			continue
		}
		_ = os.Remove(path)
	}
}
