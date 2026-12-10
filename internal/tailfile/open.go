package tailfile

import (
	"errors"
	"fmt"
	"io"
	"os"

	"tailfile/internal/format"
)

type File struct {
	file    *os.File
	path    string
	size    int64
	opts    Options
	cache   *PageCache
	header  format.FileHeader
	last    Record
	nextSeq uint64
}

func Open(path string, opts Options) (*File, error) {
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
	f := &File{
		file:  osf,
		path:  path,
		size:  info.Size(),
		opts:  opts,
		cache: NewPageCache(opts.CacheBytes, osf.ReadAt),
	}
	if f.size < int64(format.FileHeaderSize) {
		_ = osf.Close()
		return nil, &TailError{
			Class:  TailHeaderBad,
			Offset: 0,
			Length: f.size,
			Reason: "file is shorter than the file header",
		}
	}
	headerBuf := make([]byte, format.FileHeaderSize)
	if _, err := io.ReadFull(io.NewSectionReader(osf, 0, int64(len(headerBuf))), headerBuf); err != nil {
		_ = osf.Close()
		return nil, err
	}
	header, err := format.DecodeFileHeader(headerBuf)
	if err != nil {
		_ = osf.Close()
		return nil, &TailError{
			Class:  TailHeaderBad,
			Offset: 0,
			Length: int64(format.FileHeaderSize),
			Reason: err.Error(),
		}
	}
	f.header = header
	if header.FirstRecordOffset > uint64(f.size) {
		_ = osf.Close()
		return nil, &TailError{
			Class:  TailHeaderBad,
			Offset: 0,
			Length: int64(format.FileHeaderSize),
			Reason: "first record offset points past EOF",
		}
	}
	if f.size == int64(format.FileHeaderSize) {
		return f, nil
	}
	record, err := f.fastTail()
	if err == nil {
		f.last = record
		f.nextSeq = record.Seq + 1
		return f, nil
	}

	report, diagnosisErr := diagnoseFile(f)
	if diagnosisErr == nil && report != nil && report.Healthy {
		f.last.Seq = report.LastSeq
		f.last.End = uint64(report.LastEnd)
		f.nextSeq = report.LastSeq + 1
		return f, nil
	}
	_ = osf.Close()
	if report != nil && report.Error != nil {
		return nil, report.Error
	}
	if diagnosisErr != nil {
		return nil, diagnosisErr
	}
	return nil, err
}

func (f *File) Close() error {
	if f.file == nil {
		return nil
	}
	err := f.file.Close()
	f.file = nil
	return err
}

func (f *File) Path() string              { return f.path }
func (f *File) Size() int64               { return f.size }
func (f *File) NextSeq() uint64           { return f.nextSeq }
func (f *File) LastRecord() Record        { return f.last }
func (f *File) Header() format.FileHeader { return f.header }

func (f *File) CacheStats() (bytes, peak int64, hits, misses uint64) {
	return f.cache.Stats()
}

func (f *File) ReadPayload(record Record) ([]byte, error) {
	if record.PayloadLen > f.opts.MaxPayload {
		return nil, fmt.Errorf("payload length %d exceeds limit", record.PayloadLen)
	}
	payload := make([]byte, record.PayloadLen)
	off := int64(record.Start) + format.RecordHeaderSize
	if _, err := io.ReadFull(io.NewSectionReader(f.file, off, int64(len(payload))), payload); err != nil {
		return nil, err
	}
	if format.CRC(payload) != record.CRC32C {
		return nil, format.ErrBadChecksum
	}
	return payload, nil
}

func (f *File) fastTail() (Record, error) {
	if f.size < int64(format.FileHeaderSize+format.TrailerSize) {
		return Record{}, errors.New("file too short for a tail")
	}
	trailerPos := f.size - int64(format.TrailerSize)
	trailerBuf := make([]byte, format.TrailerSize)
	if _, err := f.cache.ReadAt(trailerBuf, trailerPos); err != nil {
		return Record{}, err
	}
	trailer, err := format.DecodeTrailer(trailerBuf)
	if err != nil {
		return Record{}, err
	}
	payloadLen, ok := trailer.PayloadLen()
	if !ok || payloadLen > f.opts.MaxPayload {
		return Record{}, errors.New("tail record length out of range")
	}
	end, ok := trailer.FrameEnd()
	if !ok || end != uint64(f.size) || trailer.FileEnd != uint64(f.size) {
		return Record{}, errors.New("tail file offset does not match size")
	}
	headerPos := int64(trailer.RecordStart)
	if headerPos < int64(format.FileHeaderSize) || headerPos+int64(format.RecordHeaderSize) > f.size {
		return Record{}, errors.New("tail record start out of range")
	}
	headerBuf := make([]byte, format.RecordHeaderSize)
	if _, err := f.cache.ReadAt(headerBuf, headerPos); err != nil {
		return Record{}, err
	}
	header, err := format.DecodeRecordHeader(headerBuf)
	if err != nil {
		return Record{}, err
	}
	if header.Seq != trailer.Seq || header.PayloadLen != payloadLen ||
		header.RecordStart != trailer.RecordStart ||
		header.PayloadCRC32 != trailer.PayloadCRC32 {
		return Record{}, errors.New("tail header and trailer disagree")
	}
	if header.Seq == 0 && header.RecordStart != f.header.FirstRecordOffset {
		return Record{}, errors.New("first record does not start at file header offset")
	}
	if header.Seq > 0 {
		if err := f.checkPreviousTail(header.RecordStart, header.Seq); err != nil {
			return Record{}, err
		}
	}
	payload := make([]byte, payloadLen)
	payloadOff := int64(header.RecordStart) + format.RecordHeaderSize
	if _, err := io.ReadFull(io.NewSectionReader(f.file, payloadOff, int64(payloadLen)), payload); err != nil {
		return Record{}, err
	}
	if format.CRC(payload) != header.PayloadCRC32 {
		return Record{}, format.ErrBadChecksum
	}
	return Record{
		Seq:        header.Seq,
		Start:      header.RecordStart,
		PayloadLen: header.PayloadLen,
		FrameLen:   trailer.RecordLen,
		End:        end,
		CRC32C:     header.PayloadCRC32,
	}, nil
}

func (f *File) checkPreviousTail(start, seq uint64) error {
	prevTrailerPos := int64(start) - int64(format.TrailerSize)
	if prevTrailerPos < int64(format.FileHeaderSize) {
		return errors.New("missing previous tail")
	}
	buf := make([]byte, format.TrailerSize)
	if _, err := f.cache.ReadAt(buf, prevTrailerPos); err != nil {
		return err
	}
	prev, err := format.DecodeTrailer(buf)
	if err != nil {
		return err
	}
	if prev.FileEnd != start || prev.Seq+1 != seq {
		return errors.New("previous tail does not chain")
	}
	return nil
}
