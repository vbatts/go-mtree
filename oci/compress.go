package oci

import (
	"bufio"
	"bytes"
	"fmt"
	"io"

	// These are not from the standard library so that the output, and so the
	// digest of an artifact, does not depend on the version of Go.
	"github.com/klauspost/compress/gzip"
	"github.com/klauspost/compress/zstd"
)

// Compression is how the specs in an artifact are compressed.
type Compression string

// The kinds of Compression. The zero value is for the default, which is gzip.
const (
	None Compression = "none"
	Gzip Compression = "gzip"
	Zstd Compression = "zstd"
)

// ParseCompression returns the Compression with the given name.
func ParseCompression(name string) (Compression, error) {
	switch c := Compression(name); c {
	case None, Gzip, Zstd:
		return c, nil
	}
	return "", fmt.Errorf("unknown compression %q, only none, gzip and zstd are supported", name)
}

// compress returns the compressed data, with the suffixes for its media type and
// its file name. It is always the same for the same data.
func (c Compression) compress(data []byte) (compressed []byte, mediaType, ext string, err error) {
	switch c {
	case None:
		return data, "", "", nil
	case Gzip, "":
		var buf bytes.Buffer
		w, err := gzip.NewWriterLevel(&buf, gzip.BestCompression)
		if err != nil {
			return nil, "", "", err
		}
		if _, err := w.Write(data); err != nil {
			return nil, "", "", err
		}
		if err := w.Close(); err != nil {
			return nil, "", "", err
		}
		return buf.Bytes(), gzipMediaTypeSuffix, ".gz", nil
	case Zstd:
		w, err := zstd.NewWriter(nil, zstd.WithEncoderConcurrency(1),
			// For specs the result of this is smaller than that of the best level.
			zstd.WithEncoderLevel(zstd.SpeedBetterCompression))
		if err != nil {
			return nil, "", "", err
		}
		defer w.Close()
		return w.EncodeAll(data, nil), zstdMediaTypeSuffix, ".zst", nil
	}
	return nil, "", "", fmt.Errorf("unknown compression %q", c)
}

// decompress returns the uncompressed content of r. It looks at the content to
// tell how it is compressed, like container runtimes do, as the media type is
// not always right.
func decompress(r io.Reader) (io.ReadCloser, error) {
	br := bufio.NewReaderSize(r, 64<<10)
	magic, err := br.Peek(4)
	if err != nil && err != io.EOF {
		return nil, err
	}
	switch {
	case bytes.HasPrefix(magic, []byte{0x1f, 0x8b}):
		return gzip.NewReader(br)
	case bytes.HasPrefix(magic, []byte{0x28, 0xb5, 0x2f, 0xfd}):
		zr, err := zstd.NewReader(br)
		if err != nil {
			return nil, err
		}
		return zr.IOReadCloser(), nil
	}
	return io.NopCloser(br), nil
}
