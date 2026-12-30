package bodycodec

import (
	"bufio"
	"compress/flate"
	"compress/gzip"
	"compress/zlib"
	"errors"
	"fmt"
	"io"
)

type compressedStream struct {
	src      *bufio.Reader
	encoding string
	codec    io.ReadCloser
	ended    bool
}

func (s *compressedStream) open() error {
	if s.encoding == "gzip" {
		r, err := gzip.NewReader(s.src)
		if err != nil {
			return err
		}
		r.Multistream(false)
		s.codec = r
		return nil
	}

	// HTTP deflate normally has a zlib wrapper. Some senders use raw DEFLATE.
	header, err := s.src.Peek(2)
	if err != nil {
		return err
	}
	if hasZlibHeader(header) {
		s.codec, err = zlib.NewReader(s.src)
		return err
	}
	s.codec = flate.NewReader(s.src)
	return nil
}

func (s *compressedStream) read(p []byte) (int, error) {
	if s.codec == nil {
		if err := s.open(); err != nil {
			return 0, s.failure(err)
		}
	}
	for {
		if s.ended {
			if _, err := s.src.Peek(1); err != nil {
				return 0, err
			}
			gz, ok := s.codec.(*gzip.Reader)
			if !ok {
				return 0, fmt.Errorf("%w: trailing data after deflate stream", ErrCorrupt)
			}
			if err := gz.Reset(s.src); err != nil {
				return 0, s.failure(err)
			}
			gz.Multistream(false)
			s.ended = false
		}

		n, err := s.codec.Read(p)
		if err != io.EOF {
			if err != nil {
				return n, s.failure(err)
			}
			return n, nil
		}
		// Deliver this member's bytes before waiting for another header.
		s.ended = true
		if n > 0 {
			return n, nil
		}
	}
}

func (s *compressedStream) failure(err error) error {
	if err == io.EOF {
		err = io.ErrUnexpectedEOF
	}
	var corrupt flate.CorruptInputError
	if errors.As(err, &corrupt) || errors.Is(err, io.ErrUnexpectedEOF) ||
		errors.Is(err, gzip.ErrHeader) || errors.Is(err, gzip.ErrChecksum) ||
		errors.Is(err, zlib.ErrHeader) || errors.Is(err, zlib.ErrChecksum) ||
		errors.Is(err, zlib.ErrDictionary) {
		return fmt.Errorf("%w (%s): %w", ErrCorrupt, s.encoding, err)
	}
	return fmt.Errorf("bodycodec: reading %s: %w", s.encoding, err)
}
