package tailfile

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"tailfile/internal/format"
)

type Writer struct {
	file    *os.File
	path    string
	size    int64
	nextSeq uint64
	opts    Options
}

func Create(path string, opts Options) (*Writer, error) {
	opts = opts.normalized()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return nil, err
	}
	header := format.EncodeFileHeader(format.FileHeaderSize)
	if _, err := f.Write(header); err != nil {
		_ = f.Close()
		return nil, err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return nil, err
	}
	return &Writer{
		file:    f,
		path:    path,
		size:    format.FileHeaderSize,
		nextSeq: 0,
		opts:    opts,
	}, nil
}

func OpenForAppend(path string, opts Options) (*Writer, error) {
	opts = opts.normalized()
	file, err := Open(path, opts)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return nil, err
	}
	return &Writer{
		file:    f,
		path:    path,
		size:    file.Size(),
		nextSeq: file.NextSeq(),
		opts:    opts,
	}, nil
}

func (w *Writer) Append(payload []byte) (Record, error) {
	if uint64(len(payload)) > w.opts.MaxPayload {
		return Record{}, fmt.Errorf("payload %d exceeds limit %d", len(payload), w.opts.MaxPayload)
	}
	start := uint64(w.size)
	payloadCRC := format.CRC(payload)
	recordLen := uint64(format.MinFrameSize) + uint64(len(payload))
	end, ok := frameEnd(start, uint64(len(payload)))
	if !ok {
		return Record{}, errors.New("record offset overflow")
	}
	header := format.EncodeRecordHeader(format.RecordHeader{
		Seq:          w.nextSeq,
		PayloadLen:   uint64(len(payload)),
		RecordStart:  start,
		PayloadCRC32: payloadCRC,
	})
	trailer := format.EncodeTrailer(format.Trailer{
		Seq:          w.nextSeq,
		RecordLen:    recordLen,
		RecordStart:  start,
		FileEnd:      end,
		PayloadCRC32: payloadCRC,
	})
	if err := writeAll(w.file, header); err != nil {
		return Record{}, err
	}
	if err := writeAll(w.file, payload); err != nil {
		return Record{}, err
	}
	if err := writeAll(w.file, trailer); err != nil {
		return Record{}, err
	}
	if w.opts.SyncEveryWrite {
		if err := w.file.Sync(); err != nil {
			return Record{}, err
		}
	}
	record := Record{
		Seq:        w.nextSeq,
		Start:      start,
		PayloadLen: uint64(len(payload)),
		FrameLen:   recordLen,
		End:        end,
		CRC32C:     payloadCRC,
	}
	w.size = int64(end)
	w.nextSeq++
	return record, nil
}

func (w *Writer) Sync() error {
	return w.file.Sync()
}

func (w *Writer) Close() error {
	if w.file == nil {
		return nil
	}
	err := w.file.Close()
	w.file = nil
	return err
}

func (w *Writer) Path() string { return w.path }
func (w *Writer) Size() int64  { return w.size }

func writeAll(w io.Writer, data []byte) error {
	for len(data) > 0 {
		n, err := w.Write(data)
		if err != nil {
			return err
		}
		if n == 0 {
			return io.ErrShortWrite
		}
		data = data[n:]
	}
	return nil
}
