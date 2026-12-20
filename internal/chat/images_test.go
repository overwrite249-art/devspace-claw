package chat

import (
	"bytes"
	"errors"
	"image"
	"image/color"
	"image/png"
	"testing"
	"time"
)

func pngBytes(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	img.Set(0, 0, color.RGBA{R: 200, A: 255})
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// The user shows the agent a picture: it is kept beside the log, named by its
// content, travels with the message, and goes when the chat is cleared.
func TestImagesTravelWithMessages(t *testing.T) {
	s, dir := openTemp(t)
	data := pngBytes(t, 3, 2)
	img, err := s.SaveImage(data)
	if err != nil || !imageName.MatchString(img.Name) || img.Width != 3 || img.Height != 2 || img.Type != "image/png" {
		t.Fatalf("saved %+v %v", img, err)
	}
	if again, _ := s.SaveImage(data); again.Name != img.Name {
		t.Errorf("the same bytes were saved twice: %s, %s", img.Name, again.Name)
	}
	if got, kind, err := s.ImageData(img.Name); err != nil || !bytes.Equal(got, data) || kind != "image/png" {
		t.Fatalf("read back %d bytes, %q, %v", len(got), kind, err)
	}
	for _, bad := range [][]byte{nil, []byte("not an image at all"), append([]byte("\x89PNG\r\n\x1a\n"), 0, 0)} {
		if _, err := s.SaveImage(bad); err == nil {
			t.Errorf("saved %q", bad)
		}
	}
	for _, name := range []string{"../chat.jsonl", "nope.png", img.Name + "x"} {
		if _, _, err := s.ImageData(name); !errors.Is(err, ErrNoImage) {
			t.Errorf("ImageData(%q) = %v", name, err)
		}
	}

	m, err := s.PostImages(FromUser, "", "web", "", "", []string{img.Name})
	if err != nil || len(m.Images) != 1 || m.Images[0].Width != 3 {
		t.Fatalf("posted %+v %v", m, err)
	}
	if _, err := s.PostImages(FromUser, "look", "web", "", "", []string{"000000000000000000000000.png"}); err == nil {
		t.Error("a message named an image that was never saved")
	}
	_ = s.Close()
	reopened, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = reopened.Close() })
	if msgs, _ := reopened.Before(0, 1); len(msgs) != 1 || len(msgs[0].Images) != 1 || msgs[0].Images[0].Name != img.Name {
		t.Fatalf("after reopening: %+v", msgs)
	}
	if _, err := reopened.Clear(); err != nil {
		t.Fatal(err)
	}
	if _, _, err := reopened.ImageData(img.Name); !errors.Is(err, ErrNoImage) {
		t.Errorf("an image outlived the chat it was shown in: %v", err)
	}
}

// The page uploads an image when it is pasted and sends the message later,
// maybe across a restart that compacts the log: the upload waits an hour for
// its message (it was deleted at once, and the send failed with "no such
// image"); one nobody sent goes after that.
func TestAnImageWaitsForItsMessage(t *testing.T) {
	s, _ := openTemp(t)
	compact := func() {
		t.Helper()
		s.mu.Lock()
		err := s.compact()
		s.mu.Unlock()
		if err != nil {
			t.Fatal(err)
		}
	}
	pasted, err := s.SaveImage(pngBytes(t, 3, 2))
	if err != nil {
		t.Fatal(err)
	}
	compact()
	if _, err := s.PostImages(FromUser, "look", "web", "", "", []string{pasted.Name}); err != nil {
		t.Fatalf("the upload was gone before its message: %v", err)
	}

	forgotten, err := s.SaveImage(pngBytes(t, 4, 4))
	if err != nil {
		t.Fatal(err)
	}
	pastedAgain, err := s.SaveImage(pngBytes(t, 5, 5))
	if err != nil {
		t.Fatal(err)
	}
	s.now = func() time.Time { return time.Now().Add(2 * uploadGrace) }
	// Pasted again two hours on, an upload waits from then.
	if _, err := s.SaveImage(pngBytes(t, 5, 5)); err != nil {
		t.Fatal(err)
	}
	compact()
	if _, _, err := s.ImageData(forgotten.Name); !errors.Is(err, ErrNoImage) {
		t.Errorf("an upload no message named outlived its hour: %v", err)
	}
	if _, _, err := s.ImageData(pasted.Name); err != nil {
		t.Errorf("an image a message shows went: %v", err)
	}
	if _, _, err := s.ImageData(pastedAgain.Name); err != nil {
		t.Errorf("an image pasted again went with its first upload's hour: %v", err)
	}
}

// A screenshot sent before and pasted again is a fresh upload: a Clear before
// its new message is sent does not take it with the old one (the send then
// failed with "no such image").
func TestClearSparesAnImagePastedAgain(t *testing.T) {
	s, _ := openTemp(t)
	data := pngBytes(t, 3, 3)
	img, err := s.SaveImage(data)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.PostImages(FromUser, "first time", "web", "", "", []string{img.Name}); err != nil {
		t.Fatal(err)
	}
	s.now = func() time.Time { return time.Now().Add(time.Minute) }
	if _, err := s.SaveImage(data); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Clear(); err != nil {
		t.Fatal(err)
	}
	if _, err := s.PostImages(FromUser, "again", "web", "", "", []string{img.Name}); err != nil {
		t.Errorf("the screenshot pasted again went with the cleared message: %v", err)
	}
}
