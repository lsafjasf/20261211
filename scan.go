package walfence

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
)

const walFileName = "wal-000001.log"

type scanResult struct {
	frames    []Frame
	validEnd  int64
	fileSize  int64
	tornTail  bool
	tornBytes int64
}

func walPath(dir string) string {
	return filepath.Join(dir, walFileName)
}

// ActiveWALPath returns the path of the single active WAL segment.
func ActiveWALPath(dir string) string { return walPath(dir) }

func syncDirectory(dir string) error {
	f, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer f.Close()
	return f.Sync()
}

// scanWAL reads frames in LSN order. A partially written final frame is
// reported as a torn tail rather than treated as committed data.
func scanWAL(path string) (scanResult, error) {
	f, err := os.Open(path)
	if err != nil {
		if os.IsNotExist(err) {
			return scanResult{}, nil
		}
		return scanResult{}, err
	}
	defer f.Close()

	info, err := f.Stat()
	if err != nil {
		return scanResult{}, err
	}
	result := scanResult{fileSize: info.Size()}
	var offset int64

	for {
		var header [frameHeaderSize]byte
		n, err := io.ReadFull(f, header[:])
		if err == io.EOF && n == 0 {
			break
		}
		if err == io.ErrUnexpectedEOF || (err == io.EOF && n > 0) {
			result.tornTail = true
			result.tornBytes = result.fileSize - offset
			break
		}
		if err != nil {
			return result, err
		}
		offset += int64(n)

		writerLen, keyLen, payloadLen, _, err := decodeFrameHeader(header[:])
		if err != nil {
			return result, fmt.Errorf("%w at offset %d: %v", ErrCorruptWAL, offset-frameHeaderSize, err)
		}
		bodyLen := writerLen + keyLen + payloadLen
		bodyAndCRC := make([]byte, bodyLen+frameCRCLen)
		n, err = io.ReadFull(f, bodyAndCRC)
		if err == io.ErrUnexpectedEOF || err == io.EOF {
			result.tornTail = true
			result.tornBytes = result.fileSize - offset
			break
		}
		if err != nil {
			return result, err
		}
		offset += int64(n)

		frame, err := decodeFrame(header[:], bodyAndCRC)
		if err != nil {
			return result, fmt.Errorf("%w at offset %d: %v", ErrCorruptWAL, offset-int64(len(bodyAndCRC)), err)
		}
		result.frames = append(result.frames, frame)
		result.validEnd = offset
	}

	return result, nil
}

func recoverDirectory(dir string) ([]Frame, uint64, bool, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, 1, false, nil
		}
		return nil, 0, false, err
	}

	var paths []string
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		name := entry.Name()
		if len(name) >= 4 && name[:4] == "wal-" && filepath.Ext(name) == ".log" {
			paths = append(paths, filepath.Join(dir, name))
		}
	}
	sort.Strings(paths)

	var frames []Frame
	var maxLSN uint64
	var torn bool
	for _, path := range paths {
		scan, err := scanWAL(path)
		if err != nil {
			return nil, 0, false, err
		}
		frames = append(frames, scan.frames...)
		if scan.tornTail {
			torn = true
			if err := truncateTornTail(path, scan); err != nil {
				return nil, 0, false, err
			}
		}
		for _, frame := range scan.frames {
			if frame.LSN > maxLSN {
				maxLSN = frame.LSN
			}
		}
	}
	return frames, maxLSN, torn, nil
}

func truncateTornTail(path string, scan scanResult) error {
	if scan.validEnd >= scan.fileSize {
		return nil
	}
	f, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		return err
	}
	defer f.Close()
	if err := f.Truncate(scan.validEnd); err != nil {
		return err
	}
	return f.Sync()
}

func equalBytes(a, b []byte) bool { return bytes.Equal(a, b) }
