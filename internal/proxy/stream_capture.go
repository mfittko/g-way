package proxy

import (
	"bytes"
	"io"
)

// streamingCaptureReadCloser wraps an io.ReadCloser and captures the bytes
// read into an internal buffer. At io.EOF it calls onDone once with all bytes.
// It does not call onDone after an earlier Close, a read error or a body above maxBytes.
type streamingCaptureReadCloser struct {
	rc       io.ReadCloser
	buf      *bytes.Buffer // nil when the capture has ended
	maxBytes int64         // 0 means no limit
	onDone   func([]byte)
}

func newStreamingCapture(rc io.ReadCloser, maxBytes int64, onDone func([]byte)) *streamingCaptureReadCloser {
	return &streamingCaptureReadCloser{
		rc:       rc,
		buf:      &bytes.Buffer{},
		maxBytes: maxBytes,
		onDone:   onDone,
	}
}

func (s *streamingCaptureReadCloser) Read(p []byte) (int, error) {
	n, err := s.rc.Read(p)
	if s.buf == nil {
		return n, err
	}
	if s.maxBytes > 0 && int64(s.buf.Len()+n) > s.maxBytes {
		s.buf = nil
		return n, err
	}
	s.buf.Write(p[:n])
	if err == io.EOF {
		s.onDone(s.buf.Bytes())
	}
	if err != nil {
		s.buf = nil
	}
	return n, err
}

func (s *streamingCaptureReadCloser) Close() error {
	s.buf = nil
	return s.rc.Close()
}
