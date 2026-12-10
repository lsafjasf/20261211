package tailfile

import (
	"bufio"
	"fmt"
	"io"
	"os"
	"time"

	"tailfile/internal/format"
)

func Verify(path string, opts Options) (*Report, error) {
	f, err := openForScan(path, opts)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return f.Verify()
}

func openForScan(path string, opts Options) (*File, error) {
	opts = opts.normalized()
	osf, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	info, err := osf.Stat()
	if err != nil {
		_ = osf.Close()
		return nil, err
	}
	return &File{
		file:  osf,
		path:  path,
		size:  info.Size(),
		opts:  opts,
		cache: NewPageCache(opts.CacheBytes, osf.ReadAt),
	}, nil
}

func (f *File) Verify() (*Report, error) {
	started := time.Now()
	report := &Report{Path: f.path, Size: f.size, Healthy: true}
	defer func() {
		report.ElapsedMicros = time.Since(started).Microseconds()
		report.CacheBytes, report.CachePeak, report.CacheHits, report.CacheMisses = f.cache.Stats()
	}()

	if f.size < int64(format.FileHeaderSize) {
		report.Healthy = false
		report.Error = &TailError{
			Class:  TailHeaderBad,
			Offset: 0,
			Length: f.size,
			Reason: "file is shorter than the file header",
		}
		report.Spans = []Span{report.Error.Span()}
		return report, nil
	}
	headerBuf := make([]byte, format.FileHeaderSize)
	if err := f.readFull(headerBuf, 0); err != nil {
		report.Healthy = false
		report.Error = &TailError{Class: TailHeaderBad, Length: f.size, Reason: err.Error()}
		report.Spans = []Span{report.Error.Span()}
		return report, nil
	}
	report.ScanBytes += int64(len(headerBuf))
	header, err := format.DecodeFileHeader(headerBuf)
	if err != nil {
		report.Healthy = false
		report.Error = &TailError{
			Class:  TailHeaderBad,
			Offset: 0,
			Length: int64(format.FileHeaderSize),
			Reason: err.Error(),
		}
		report.Spans = []Span{report.Error.Span()}
		return report, nil
	}
	f.header = header
	if header.FirstRecordOffset > uint64(f.size) {
		report.Healthy = false
		report.Error = &TailError{
			Class:  TailHeaderBad,
			Offset: 0,
			Length: int64(format.FileHeaderSize),
			Reason: "first record offset points past EOF",
		}
		report.Spans = []Span{report.Error.Span()}
		return report, nil
	}
	report.ValidBytes = int64(format.FileHeaderSize)
	report.LastEnd = int64(format.FileHeaderSize)

	pos := int64(header.FirstRecordOffset)
	expectedSeq := uint64(0)
	hasLast := false
	lastSeq := uint64(0)
	var payloadBuf []byte
	reader := bufio.NewReaderSize(io.NewSectionReader(f.file,
		int64(header.FirstRecordOffset), f.size-int64(header.FirstRecordOffset)), 1<<20)
	for pos < f.size {
		if f.size-pos < int64(format.RecordHeaderSize) {
			return f.finishTail(report, pos, lastSeq, hasLast, expectedSeq,
				"short record header")
		}
		headerPeek, err := reader.Peek(format.RecordHeaderSize)
		if err != nil {
			return f.finishTail(report, pos, lastSeq, hasLast, expectedSeq, err.Error())
		}
		recordHeader, err := format.DecodeRecordHeader(headerPeek)
		if err != nil {
			return f.finishTail(report, pos, lastSeq, hasLast, expectedSeq, err.Error())
		}
		_, _ = reader.Discard(format.RecordHeaderSize)
		report.ScanBytes += int64(format.RecordHeaderSize)
		if recordHeader.Seq != expectedSeq {
			return f.finishTail(report, pos, lastSeq, hasLast, expectedSeq,
				fmt.Sprintf("record sequence %d, expected %d", recordHeader.Seq, expectedSeq))
		}
		if recordHeader.RecordStart != uint64(pos) {
			return f.finishTail(report, pos, lastSeq, hasLast, expectedSeq,
				fmt.Sprintf("record start %d, expected %d", recordHeader.RecordStart, pos))
		}
		if recordHeader.PayloadLen > f.opts.MaxPayload {
			return f.finishTail(report, pos, lastSeq, hasLast, expectedSeq,
				fmt.Sprintf("payload length %d exceeds limit", recordHeader.PayloadLen))
		}
		payloadEnd := uint64(pos) + format.RecordHeaderSize + recordHeader.PayloadLen
		frameEnd := payloadEnd + format.TrailerSize
		if frameEnd > uint64(f.size) {
			return f.finishTail(report, pos, lastSeq, hasLast, expectedSeq,
				"record extends past EOF")
		}
		payload := payloadBuf[:0]
		var payloadCRC uint32
		if recordHeader.PayloadLen <= uint64(reader.Size()) {
			payload, err = reader.Peek(int(recordHeader.PayloadLen))
			if err != nil {
				return f.finishTail(report, pos, lastSeq, hasLast, expectedSeq, err.Error())
			}
			payloadCRC = format.CRC(payload)
			_, _ = reader.Discard(int(recordHeader.PayloadLen))
		} else {
			if uint64(cap(payloadBuf)) < recordHeader.PayloadLen {
				payloadBuf = make([]byte, recordHeader.PayloadLen)
			}
			payload = payloadBuf[:recordHeader.PayloadLen]
			if _, err := io.ReadFull(reader, payload); err != nil {
				return f.finishTail(report, pos, lastSeq, hasLast, expectedSeq, err.Error())
			}
			payloadCRC = format.CRC(payload)
		}
		report.ScanBytes += int64(len(payload))
		if payloadCRC != recordHeader.PayloadCRC32 {
			return f.finishRecordCorrupt(report, pos, int64(payloadEnd), recordHeader.Seq)
		}
		trailerPeek, err := reader.Peek(format.TrailerSize)
		if err != nil {
			return f.finishTail(report, pos, lastSeq, hasLast, expectedSeq, err.Error())
		}
		trailer, err := format.DecodeTrailer(trailerPeek)
		if err != nil {
			return f.finishTail(report, pos, lastSeq, hasLast, expectedSeq, err.Error())
		}
		_, _ = reader.Discard(format.TrailerSize)
		report.ScanBytes += int64(format.TrailerSize)
		payloadLen, ok := trailer.PayloadLen()
		if !ok || payloadLen != recordHeader.PayloadLen ||
			trailer.Seq != recordHeader.Seq ||
			trailer.RecordStart != recordHeader.RecordStart ||
			trailer.PayloadCRC32 != recordHeader.PayloadCRC32 ||
			trailer.FileEnd != frameEnd {
			return f.finishTail(report, pos, lastSeq, hasLast, expectedSeq,
				"record header and tail marker disagree")
		}
		pos = int64(frameEnd)
		lastSeq = recordHeader.Seq
		hasLast = true
		report.Records++
		report.LastSeq = recordHeader.Seq
		report.LastEnd = int64(frameEnd)
		report.ValidBytes = int64(frameEnd)
		expectedSeq++
	}
	return report, nil
}

func (f *File) finishTail(report *Report, pos int64, lastSeq uint64, hasLast bool,
	expectedSeq uint64, reason string) (*Report, error) {
	report.Healthy = false
	report.Error = f.classifyFailure(pos, report.LastEnd, lastSeq, hasLast, expectedSeq, reason)
	report.Spans = []Span{report.Error.Span()}
	return report, nil
}

func (f *File) finishRecordCorrupt(report *Report, start, payloadEnd int64, seq uint64) (*Report, error) {
	report.Healthy = false
	length := payloadEnd + int64(format.TrailerSize) - start
	if length > f.size-start {
		length = f.size - start
	}
	report.Error = &TailError{
		Class:        TailRecordBad,
		Offset:       start,
		Length:       length,
		Reason:       "payload checksum mismatch",
		RecoveredEnd: report.LastEnd,
		LastSeq:      seq,
		HasLast:      true,
	}
	report.Spans = []Span{report.Error.Span()}
	return report, nil
}

func (f *File) readFull(buf []byte, off int64) error {
	if off < 0 || off+int64(len(buf)) > f.size {
		return io.ErrUnexpectedEOF
	}
	n, err := f.cache.ReadAt(buf, off)
	if err != nil {
		return err
	}
	if n != len(buf) {
		return io.ErrUnexpectedEOF
	}
	return nil
}
