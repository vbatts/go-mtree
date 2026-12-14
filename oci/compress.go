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
//
// The default is gzip, as it can be read everywhere and there is little to gain
// from zstd: well over half of a compressed spec can be SHA-256 digests, which do
// not compress. These are the sizes of the spec of the root filesystem with
// DefaultKeywords, and the times to decompress it:
//
//	image                             none     gzip     zstd  zstd saves    gzip / zstd
//	debian:testing                  549 KB   203 KB   199 KB          2%   2.2 / 0.5 ms
//	catthehacker/ubuntu:act-22.04  4.34 MB  1.22 MB  1.10 MB         10%  13.5 / 2.8 ms
//	nextcloud:35                   5.66 MB  1.93 MB  1.82 MB          5%  19.7 / 4.5 ms
//
// This was measured in December 2026 on linux/amd64 with v1.20.3 of
// github.com/klauspost/compress, at the levels that are used here: the best one
// for gzip, and the "better" one for zstd. The "best" one for zstd is slower, and
// its output was larger for each of these.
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
