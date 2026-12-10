package walcap

import (
	"errors"
	"fmt"
	"os"
)

var errStopScan = errors.New("walcap: stop scan")

type segmentScan struct {
	path        string
	sealed      bool
	records     int
	physicalLen int64
	validEnd    int64
	tailIgnored bool
}

// scanSegment reads committed-by-construction records. An unsealed final
// segment may end in a torn write; allowTornTail makes that suffix invisible
// without hiding corruption in a sealed segment.
func scanSegment(path string, id uint64, maxPayload int64, allowTornTail bool,
	fn func(seq uint64, payload []byte) error) (segmentScan, error) {
	result := segmentScan{path: path}
	f, err := os.Open(path)
	if err != nil {
		return result, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return result, err
	}
	result.physicalLen = info.Size()
	if info.Size() < segmentHeaderSize {
		return result, fmt.Errorf("%w: %s: short segment header", ErrCorrupt, path)
	}

	var header [segmentHeaderSize]byte
	if _, err := f.ReadAt(header[:], 0); err != nil {
		return result, err
	}
	if err := decodeSegmentHeader(header[:], id); err != nil {
		return result, err
	}

	parseLimit := info.Size()
	if info.Size() >= segmentHeaderSize+segmentFooterSize {
		var footer [segmentFooterSize]byte
		footerAt := info.Size() - segmentFooterSize
		if _, err := f.ReadAt(footer[:], footerAt); err != nil {
			return result, err
		}
		if dataLen, records, ok := decodeSegmentFooter(footer[:]); ok &&
			dataLen >= 0 && segmentHeaderSize+dataLen+segmentFooterSize == info.Size() {
			result.sealed = true
			result.records = records
			parseLimit = segmentHeaderSize + dataLen
		}
	}

	offset := int64(segmentHeaderSize)
	seen := 0
	for offset < parseLimit {
		remaining := parseLimit - offset
		if remaining < recordHeaderSize {
			return finishTorn(result, offset, allowTornTail)
		}
		var recHeader [recordHeaderSize]byte
		if _, err := f.ReadAt(recHeader[:], offset); err != nil {
			return result, err
		}
		meta, err := decodeRecordHeader(recHeader[:])
		if err != nil {
			return finishTorn(result, offset, allowTornTail)
		}
		if int64(meta.payloadLen) > maxPayload {
			return finishTorn(result, offset, allowTornTail)
		}
		if int64(meta.totalLen) > remaining {
			return finishTorn(result, offset, allowTornTail)
		}
		payload := make([]byte, meta.payloadLen)
		if _, err := f.ReadAt(payload, offset+recordHeaderSize); err != nil {
			return result, err
		}
		if crc32c(payload) != meta.payloadCRC {
			return finishTorn(result, offset, allowTornTail)
		}
		seen++
		if fn != nil {
			if err := fn(meta.seq, payload); err != nil {
				if errors.Is(err, errStopScan) {
					result.validEnd = offset
					result.records = seen - 1
					return result, nil
				}
				return result, err
			}
		}
		offset += int64(meta.totalLen)
	}
	result.validEnd = offset
	if result.sealed {
		if seen != result.records {
			return result, fmt.Errorf("%w: %s: footer record count %d != %d",
				ErrCorrupt, path, result.records, seen)
		}
	} else {
		result.records = seen
	}
	return result, nil
}

func finishTorn(result segmentScan, offset int64, allow bool) (segmentScan, error) {
	result.validEnd = offset
	if result.sealed || !allow {
		return result, fmt.Errorf("%w: %s: partial record at offset %d",
			ErrCorrupt, result.path, offset)
	}
	result.tailIgnored = true
	return result, nil
}
