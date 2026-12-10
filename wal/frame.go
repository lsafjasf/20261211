package wal

import (
	"encoding/binary"
	"hash/crc32"
	"io"
	"os"
	"sort"
)

const (
	chunkMagic          = "WLC1"
	chunkVersion   byte = 1
	chunkHeaderLen      = 4 + 1 + 1 + 2 + 8 + 4 + 4 + 4 + 4
	crcLen              = 4
)

// Record is one logically appended WAL record after chunk reassembly.
type Record struct {
	Writer  string
	Seq     uint64
	Payload []byte
}

type chunkFrame struct {
	Writer        string
	Seq           uint64
	Index         uint32
	Count         uint32
	TotalLength   uint32
	PayloadLength uint32
	Payload       []byte
}

func encodeChunkFrame(writer string, seq uint64, index, count, totalLength uint32, data []byte) ([]byte, error) {
	if len(writer) == 0 || len(writer) > 65535 {
		return nil, ErrInvalidWriter
	}
	if len(data) > 1<<32-1 || totalLength > 1<<32-1 {
		return nil, ErrPayloadTooLarge
	}

	frame := make([]byte, 0, chunkHeaderLen+len(writer)+len(data)+crcLen)
	frame = append(frame, chunkMagic...)
	frame = append(frame, chunkVersion, 0)

	var uint16Value [2]byte
	binary.BigEndian.PutUint16(uint16Value[:], uint16(len(writer)))
	frame = append(frame, uint16Value[:]...)

	var uint64Value [8]byte
	binary.BigEndian.PutUint64(uint64Value[:], seq)
	frame = append(frame, uint64Value[:]...)

	var uint32Value [4]byte
	binary.BigEndian.PutUint32(uint32Value[:], index)
	frame = append(frame, uint32Value[:]...)
	binary.BigEndian.PutUint32(uint32Value[:], count)
	frame = append(frame, uint32Value[:]...)
	binary.BigEndian.PutUint32(uint32Value[:], totalLength)
	frame = append(frame, uint32Value[:]...)
	binary.BigEndian.PutUint32(uint32Value[:], uint32(len(data)))
	frame = append(frame, uint32Value[:]...)

	frame = append(frame, writer...)
	frame = append(frame, data...)

	checksum := crc32.ChecksumIEEE(frame)
	binary.BigEndian.PutUint32(uint32Value[:], checksum)
	frame = append(frame, uint32Value[:]...)
	return frame, nil
}

// Recover reads chunk frames and reassembles complete logical records.
func Recover(path string) ([]Record, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()

	chunks, err := ReadChunkFrames(file)
	return AssembleRecords(chunks), err
}

func ReadChunkFrames(r io.Reader) ([]chunkFrame, error) {
	var chunks []chunkFrame
	for {
		header := make([]byte, chunkHeaderLen)
		read, err := io.ReadFull(r, header)
		if err == io.EOF && read == 0 {
			return chunks, nil
		}
		if err == io.ErrUnexpectedEOF || err == io.EOF {
			return chunks, ErrTornTail
		}
		if err != nil {
			return chunks, err
		}
		if string(header[:4]) != chunkMagic || header[4] != chunkVersion {
			return chunks, ErrChecksum
		}

		writerLength := int(binary.BigEndian.Uint16(header[6:8]))
		chunk := chunkFrame{
			Writer:        "",
			Seq:           binary.BigEndian.Uint64(header[8:16]),
			Index:         binary.BigEndian.Uint32(header[16:20]),
			Count:         binary.BigEndian.Uint32(header[20:24]),
			TotalLength:   binary.BigEndian.Uint32(header[24:28]),
			PayloadLength: binary.BigEndian.Uint32(header[28:32]),
		}
		if chunk.Count == 0 || chunk.Index >= chunk.Count ||
			uint64(chunk.PayloadLength) > uint64(chunk.TotalLength) {
			return chunks, ErrChecksum
		}

		body := make([]byte, writerLength+int(chunk.PayloadLength)+crcLen)
		if _, err := io.ReadFull(r, body); err != nil {
			return chunks, ErrTornTail
		}
		dataEnd := writerLength + int(chunk.PayloadLength)
		expectedCRC := binary.BigEndian.Uint32(body[dataEnd:])
		checksum := crc32.ChecksumIEEE(append(append([]byte{}, header...), body[:dataEnd]...))
		if checksum != expectedCRC {
			return chunks, ErrChecksum
		}

		chunk.Writer = string(body[:writerLength])
		chunk.Payload = append([]byte(nil), body[writerLength:dataEnd]...)
		chunks = append(chunks, chunk)
	}
}

func AssembleRecords(chunks []chunkFrame) []Record {
	type assembly struct {
		writer      string
		count       uint32
		totalLength uint32
		parts       map[uint32][]byte
	}
	bySeq := make(map[uint64]*assembly)
	seqs := make([]uint64, 0)

	for _, chunk := range chunks {
		item := bySeq[chunk.Seq]
		if item == nil {
			item = &assembly{
				writer:      chunk.Writer,
				count:       chunk.Count,
				totalLength: chunk.TotalLength,
				parts:       make(map[uint32][]byte, chunk.Count),
			}
			bySeq[chunk.Seq] = item
			seqs = append(seqs, chunk.Seq)
		}
		item.parts[chunk.Index] = chunk.Payload
	}

	sort.Slice(seqs, func(i, j int) bool { return seqs[i] < seqs[j] })
	records := make([]Record, 0, len(seqs))
	for _, seq := range seqs {
		item := bySeq[seq]
		if uint32(len(item.parts)) != item.count {
			continue
		}
		payload := make([]byte, 0, item.totalLength)
		for index := uint32(0); index < item.count; index++ {
			part, ok := item.parts[index]
			if !ok {
				payload = nil
				break
			}
			payload = append(payload, part...)
		}
		if payload == nil || uint32(len(payload)) != item.totalLength {
			continue
		}
		records = append(records, Record{Writer: item.writer, Seq: seq, Payload: payload})
	}
	return records
}
