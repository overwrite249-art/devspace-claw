package tools

import (
	"bufio"
	"bytes"
	"fmt"
	"io"
	"unicode/utf8"
)

// maxReadLineBytes bounds one returned line. bufio.Scanner refused any line
// over 1 MiB and failed the whole read; a minified bundle or a data file with
// one enormous line is now read like any other, with that line cut short and
// marked, so its length can never blow the caller's context.
const maxReadLineBytes = 4 * 1024

// binarySniffBytes is how much of a file is inspected for NUL bytes.
const binarySniffBytes = 8000

// lineReader yields lines of any length while holding at most
// maxReadLineBytes of each one.
type lineReader struct {
	r   *bufio.Reader
	buf []byte
}

func newLineReader(r io.Reader) *lineReader {
	return &lineReader{r: bufio.NewReaderSize(r, 64*1024)}
}

// next returns the next line without its terminator. With keep false the line
// is only counted, which is how lines outside the requested window are
// skipped without copying them. clipped reports that the line was longer than
// maxReadLineBytes; the returned text then ends in a marker saying how many
// bytes were dropped. It returns io.EOF after the last line.
func (l *lineReader) next(keep bool) (text string, clipped bool, err error) {
	l.buf = l.buf[:0]
	total := 0
	// The last two bytes read, to find the terminator of a line longer than
	// the buffer.
	var prev, last byte
	for {
		chunk, rerr := l.r.ReadSlice('\n')
		total += len(chunk)
		switch n := len(chunk); {
		case n >= 2:
			prev, last = chunk[n-2], chunk[n-1]
		case n == 1:
			prev, last = last, chunk[0]
		}
		if room := maxReadLineBytes - len(l.buf); keep && room > 0 {
			l.buf = append(l.buf, chunk[:min(room, len(chunk))]...)
		}
		switch rerr {
		case nil:
		case bufio.ErrBufferFull:
			continue
		case io.EOF:
			if total == 0 {
				return "", false, io.EOF
			}
		default:
			return "", false, rerr
		}
		break
	}
	if !keep {
		return "", false, nil
	}

	// The terminator is not part of the line: a line of exactly the limit is
	// whole, and a cut line's marker counts only the content it dropped.
	length := total
	switch {
	case last == '\n' && prev == '\r' && total >= 2:
		length -= 2
	case last == '\n', last == '\r':
		length--
	}
	if length <= maxReadLineBytes {
		return string(l.buf[:length]), false, nil
	}
	line := l.buf
	// Do not end on half a character.
	for i := 1; i <= utf8.UTFMax && i <= len(line); i++ {
		if utf8.RuneStart(line[len(line)-i]) {
			if !utf8.FullRune(line[len(line)-i:]) {
				line = line[:len(line)-i]
			}
			break
		}
	}
	return string(line) + clipMarker(length-len(line)), true, nil
}

// looksBinary applies git's rule of thumb: a NUL byte in the first few
// kilobytes means the file is not text. It rewinds the reader when it is done.
func looksBinary(f io.ReadSeeker) bool {
	head := make([]byte, binarySniffBytes)
	n, _ := io.ReadFull(f, head)
	_, _ = f.Seek(0, io.SeekStart)
	return bytes.IndexByte(head[:n], 0) >= 0
}

// describeBinary is the whole answer to reading a binary file.
func describeBinary(file FileRead) string {
	return fmt.Sprintf("%s is a binary file (%s, sha256 %s); its content is not shown. Use bash (xxd, base64, file) to inspect it, or write with contentBase64 to replace it.",
		file.Path, formatSize(file.Bytes), shortSha(file.Sha256))
}
