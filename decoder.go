package sls

import (
	"bytes"
	"errors"
)

// ErrDecoderFinished is returned when Feed is called after Finish.
var ErrDecoderFinished = errors.New("sls: decoder already finished")

type state uint8

const (
	stMagic state = iota
	stBodyLen
	stItemLen
	stPayload
	stSentinel
	stAfterSentinel
	stSkipBody
	stResync
)

// Decoder incrementally parses an SLS/1 stream. Feed may be called with any
// chunk sizes; output events depend only on the concatenated bytes. Payload
// slices are valid only for the duration of the handler call.
type Decoder struct {
	handler Handler
	limits  Limits

	buf      []byte
	off      int
	itemBuf  []byte
	carry    []byte
	borrowed bool

	state          state
	listIndex      uint64
	itemIndex      uint32
	itemsInList    uint32
	bodyRemaining  uint32
	itemRemaining  uint32
	listOpen       bool
	listErr        ErrorKind
	finished       bool
	handlerFailure error
}

// NewDecoder returns a decoder using limits. A nil handler accepts and
// discards all events. Zero limit fields select DefaultLimits.
func NewDecoder(handler Handler, limits Limits) *Decoder {
	if handler == nil {
		handler = func(Event) error { return nil }
	}
	return &Decoder{
		handler: handler,
		limits:  limits.normalized(),
		state:   stMagic,
	}
}

// Feed consumes p. It returns only handler errors; malformed input is reported
// through EventListEnd.Err and does not stop decoding.
func (d *Decoder) Feed(p []byte) error {
	if d.finished {
		return ErrDecoderFinished
	}
	if d.handlerFailure != nil {
		return d.handlerFailure
	}
	pending := len(d.buf) - d.off
	if pending > 0 {
		if d.state == stResync {
			d.buf = append(d.buf, p...)
			p = nil
		} else {
			n := min(d.nextFieldNeed(), len(p))
			d.buf = append(d.buf, p[:n]...)
			p = p[n:]
		}
		if err := d.drive(false); err != nil {
			return err
		}
		if len(d.buf)-d.off > 0 && len(p) > 0 {
			d.buf = append(d.buf, p...)
			p = nil
			if err := d.drive(false); err != nil {
				return err
			}
		}
	}
	if len(p) > 0 {
		d.buf = p
		d.off = 0
		d.borrowed = true
		err := d.drive(false)
		d.releaseBorrowed()
		return err
	}
	d.compact()
	return nil
}

// Finish signals EOF. It is idempotent. Incomplete trailing data is reported
// as ErrTruncatedTail (or ErrMissingTerminator when the body is complete).
func (d *Decoder) Finish() error {
	if d.finished {
		return nil
	}
	d.finished = true
	if d.handlerFailure != nil {
		return d.handlerFailure
	}
	return d.drive(true)
}

// Reset clears protocol state while retaining internal buffers. The handler
// and limits are unchanged.
func (d *Decoder) Reset() {
	d.off = 0
	d.buf = d.buf[:0]
	d.itemBuf = d.itemBuf[:0]
	d.carry = d.carry[:0]
	d.borrowed = false
	d.state = stMagic
	d.listIndex = 0
	d.itemIndex = 0
	d.itemsInList = 0
	d.bodyRemaining = 0
	d.itemRemaining = 0
	d.listOpen = false
	d.listErr = ErrNone
	d.finished = false
	d.handlerFailure = nil
}

func (d *Decoder) compact() {
	if d.borrowed {
		return
	}
	if d.off == 0 {
		return
	}
	n := copy(d.buf, d.buf[d.off:])
	d.buf = d.buf[:n]
	d.off = 0
}

func (d *Decoder) releaseBorrowed() {
	if !d.borrowed {
		return
	}
	leftover := d.buf[d.off:]
	if len(leftover) == 0 {
		d.buf = nil
		d.off = 0
		d.borrowed = false
		return
	}
	d.carry = append(d.carry[:0], leftover...)
	d.buf = d.carry
	d.off = 0
	d.borrowed = false
}

func (d *Decoder) nextFieldNeed() int {
	switch d.state {
	case stPayload, stSkipBody:
		return 0
	default:
		return 4
	}
}

func (d *Decoder) emit(e Event) error {
	if d.handlerFailure != nil {
		return d.handlerFailure
	}
	if err := d.handler(e); err != nil {
		d.handlerFailure = err
		return err
	}
	return nil
}

func (d *Decoder) beginList() error {
	d.listOpen = true
	d.itemsInList = 0
	d.itemIndex = 0
	d.bodyRemaining = 0
	d.itemRemaining = 0
	d.itemBuf = d.itemBuf[:0]
	d.listErr = ErrNone
	return d.emit(Event{Type: EventListStart, List: d.listIndex})
}

func (d *Decoder) endList(kind ErrorKind) error {
	if !d.listOpen {
		if err := d.beginList(); err != nil {
			return err
		}
	}
	d.listOpen = false
	err := d.emit(Event{
		Type:      EventListEnd,
		List:      d.listIndex,
		ItemIndex: d.itemsInList,
		Err:       kind,
	})
	d.listIndex++
	return err
}

func (d *Decoder) record(kind ErrorKind) {
	if d.listErr == ErrNone {
		d.listErr = kind
	}
}

func (d *Decoder) emitItem(item []byte) error {
	return d.emit(Event{
		Type:      EventItem,
		List:      d.listIndex,
		Item:      item,
		ItemIndex: d.itemIndex,
	})
}

// skipBody abandons the rest of body_len. It streams through the bytes, so a
// corrupt body cannot force the decoder to buffer the whole frame.
func (d *Decoder) skipBody() {
	avail := len(d.buf) - d.off
	if uint32(avail) >= d.bodyRemaining {
		d.off += int(d.bodyRemaining)
		d.bodyRemaining = 0
		d.state = stSentinel
		return
	}
	d.off = len(d.buf)
	d.bodyRemaining -= uint32(avail)
	d.state = stSkipBody
}

func (d *Decoder) drive(eof bool) error {
	for {
		if d.state == stMagic && !d.listOpen {
			handled, err := d.tryFastFrame()
			if err != nil {
				return err
			}
			if handled {
				continue
			}
		}
		avail := len(d.buf) - d.off
		switch d.state {
		case stMagic:
			if avail == 0 {
				return nil
			}
			if avail < 4 {
				if !eof {
					return nil
				}
				if err := d.beginList(); err != nil {
					return err
				}
				if err := d.endList(ErrTruncatedTail); err != nil {
					return err
				}
				d.off = len(d.buf)
				continue
			}
			w := be32(d.buf[d.off:])
			if w == Magic {
				if err := d.beginList(); err != nil {
					return err
				}
				d.off += 4
				d.state = stBodyLen
				continue
			}
			if err := d.beginList(); err != nil {
				return err
			}
			if err := d.endList(ErrBadMagic); err != nil {
				return err
			}
			d.state = stResync

		case stBodyLen:
			if avail < 4 {
				if !eof {
					return nil
				}
				if err := d.endList(ErrTruncatedTail); err != nil {
					return err
				}
				d.off = len(d.buf)
				d.state = stMagic
				continue
			}
			bodyLen := be32(d.buf[d.off:])
			d.off += 4
			if bodyLen > d.limits.MaxBodyBytes {
				d.record(ErrListTooLarge)
				if err := d.endList(d.listErr); err != nil {
					return err
				}
				d.state = stResync
				continue
			}
			d.bodyRemaining = bodyLen
			d.itemsInList = 0
			d.itemIndex = 0
			if bodyLen == 0 {
				d.state = stSentinel
			} else {
				d.state = stItemLen
			}

		case stItemLen:
			if d.bodyRemaining == 0 {
				d.state = stSentinel
				continue
			}
			if d.bodyRemaining < 4 {
				d.record(ErrBodyMismatch)
				d.skipBody()
				continue
			}
			if avail < 4 {
				if !eof {
					return nil
				}
				if err := d.endList(ErrTruncatedTail); err != nil {
					return err
				}
				d.off = len(d.buf)
				d.state = stMagic
				continue
			}
			itemLen := be32(d.buf[d.off:])
			switch {
			case itemLen == Sentinel:
				// A sentinel appeared before body_len was consumed. The body
				// header and the sentinel disagree; abandon the body but keep
				// the just-consumed sentinel as the list terminator.
				d.off += 4
				d.record(ErrBodyMismatch)
				d.bodyRemaining = 0
				d.state = stAfterSentinel
			case itemLen == Magic:
				// The next frame begins at an item boundary, so this frame was
				// truncated. Replay Magic as the next frame header.
				d.record(ErrTruncatedTail)
				if err := d.endList(d.listErr); err != nil {
					return err
				}
				d.state = stMagic
			case itemLen > d.limits.MaxItemBytes:
				d.record(ErrItemTooLarge)
				d.off += 4
				d.bodyRemaining -= 4
				d.skipBody()
			case uint64(itemLen)+4 > uint64(d.bodyRemaining):
				d.record(ErrBodyMismatch)
				d.off += 4
				d.bodyRemaining -= 4
				d.skipBody()
			case d.itemsInList >= d.limits.MaxItems:
				d.record(ErrTooManyItems)
				d.off += 4
				d.bodyRemaining -= 4
				d.skipBody()
			default:
				d.off += 4
				d.bodyRemaining -= 4
				d.itemRemaining = itemLen
				d.itemIndex = d.itemsInList
				d.itemsInList++
				d.itemBuf = d.itemBuf[:0]
				if itemLen == 0 {
					if err := d.emitItem(nil); err != nil {
						return err
					}
					d.state = stItemLen
				} else {
					d.state = stPayload
				}
			}

		case stPayload:
			if avail == 0 {
				if eof {
					if err := d.endList(ErrTruncatedTail); err != nil {
						return err
					}
					d.off = len(d.buf)
					d.state = stMagic
					continue
				}
				return nil
			}
			n := int(d.itemRemaining)
			if avail < n {
				n = avail
			}
			if n == int(d.itemRemaining) && len(d.itemBuf) == 0 {
				item := d.buf[d.off : d.off+n]
				d.off += n
				d.bodyRemaining -= uint32(n)
				d.itemRemaining = 0
				d.state = stItemLen
				if err := d.emitItem(item); err != nil {
					return err
				}
				continue
			}
			d.itemBuf = append(d.itemBuf, d.buf[d.off:d.off+n]...)
			d.off += n
			d.bodyRemaining -= uint32(n)
			d.itemRemaining -= uint32(n)
			if d.itemRemaining == 0 {
				d.state = stItemLen
				if err := d.emitItem(d.itemBuf); err != nil {
					return err
				}
				continue
			}
			if eof {
				if err := d.endList(ErrTruncatedTail); err != nil {
					return err
				}
				d.off = len(d.buf)
				d.state = stMagic
				continue
			}
			return nil

		case stSentinel:
			if avail == 0 {
				if eof {
					if err := d.endList(ErrMissingTerminator); err != nil {
						return err
					}
					d.off = len(d.buf)
					d.state = stMagic
					continue
				}
				return nil
			}
			if avail < 4 {
				if !eof {
					return nil
				}
				if err := d.endList(ErrTruncatedTail); err != nil {
					return err
				}
				d.off = len(d.buf)
				d.state = stMagic
				continue
			}
			w := be32(d.buf[d.off:])
			if w == Sentinel {
				d.off += 4
				d.state = stAfterSentinel
				continue
			}
			if w == Magic {
				d.record(ErrMissingTerminator)
				if err := d.endList(d.listErr); err != nil {
					return err
				}
				d.state = stMagic
				continue
			}
			d.off += 4
			d.record(ErrBodyMismatch)
			if d.off >= 3 {
				d.off -= 3
			} else {
				d.off = 0
			}
			if err := d.endList(d.listErr); err != nil {
				return err
			}
			d.state = stResync

		case stAfterSentinel:
			if avail < 4 {
				if !eof {
					return nil
				}
				if err := d.endList(d.listErr); err != nil {
					return err
				}
				d.state = stMagic
				continue
			}
			w := be32(d.buf[d.off:])
			switch w {
			case Magic:
				if err := d.endList(d.listErr); err != nil {
					return err
				}
				d.state = stMagic
			case Sentinel:
				if d.listErr == ErrNone {
					d.listErr = ErrDuplicateTerminator
				}
				d.off += 4
			default:
				if err := d.endList(d.listErr); err != nil {
					return err
				}
				if err := d.beginList(); err != nil {
					return err
				}
				if err := d.endList(ErrBadMagic); err != nil {
					return err
				}
				d.state = stResync
			}

		case stSkipBody:
			if avail == 0 {
				if eof {
					kind := d.listErr
					if kind == ErrNone {
						kind = ErrTruncatedTail
					}
					if err := d.endList(kind); err != nil {
						return err
					}
					d.off = len(d.buf)
					d.state = stMagic
					continue
				}
				return nil
			}
			n := min(d.bodyRemaining, uint32(avail))
			d.off += int(n)
			d.bodyRemaining -= n
			if d.bodyRemaining == 0 {
				d.state = stSentinel
			}

		case stResync:
			if avail == 0 {
				return nil
			}
			if i := bytes.Index(d.buf[d.off:], magicBytes[:]); i >= 0 {
				d.off += i
				d.state = stMagic
				continue
			}
			if avail > 3 {
				d.off = len(d.buf) - 3
			}
			if eof {
				d.off = len(d.buf)
				d.state = stMagic
				continue
			}
			return nil
		}
	}
}

// tryFastFrame parses a complete valid frame in one tight pass. It is the
// throughput path: all checks still run, but per-item state transitions are
// skipped. Any malformed or incomplete frame falls back to the incremental
// state machine at the exact point where fast parsing stopped.
func (d *Decoder) tryFastFrame() (bool, error) {
	avail := len(d.buf) - d.off
	if avail < 12 {
		return false, nil
	}
	if be32(d.buf[d.off:]) != Magic {
		return false, nil
	}
	bodyLen := be32(d.buf[d.off+4:])
	if bodyLen > d.limits.MaxBodyBytes {
		return false, nil
	}
	total := int(bodyLen) + 12
	if avail < total {
		return false, nil
	}
	bodyStart := d.off + 8
	bodyEnd := bodyStart + int(bodyLen)
	if be32(d.buf[bodyEnd:]) != Sentinel {
		return false, nil
	}
	if err := d.beginList(); err != nil {
		return true, err
	}
	body := d.buf[bodyStart:bodyEnd]
	bodySize := len(body)
	handler := d.handler
	list := d.listIndex
	maxItem := d.limits.MaxItemBytes
	maxItems := d.limits.MaxItems
	p := 0
	count := uint32(0)
	for p < bodySize {
		if bodySize-p < 4 {
			d.fastFallback(bodyStart, p, bodyLen, count)
			return true, nil
		}
		n := be32(body[p:])
		if n > maxItem || n > uint32(bodySize-p-4) || count >= maxItems {
			d.fastFallback(bodyStart, p, bodyLen, count)
			return true, nil
		}
		item := body[p+4 : p+4+int(n)]
		if err := handler(Event{
			Type:      EventItem,
			List:      list,
			Item:      item,
			ItemIndex: count,
		}); err != nil {
			d.handlerFailure = err
			return true, err
		}
		count++
		p += 4 + int(n)
	}
	d.itemsInList = count
	d.itemIndex = count
	d.bodyRemaining = 0
	d.itemRemaining = 0
	d.listErr = ErrNone
	d.listOpen = true
	d.off = bodyEnd + 4
	d.state = stAfterSentinel
	return true, nil
}

func (d *Decoder) fastFallback(bodyStart, p int, bodyLen, count uint32) {
	d.off = bodyStart + p
	d.bodyRemaining = bodyLen - uint32(p)
	d.itemsInList = count
	d.itemIndex = count
	d.listOpen = true
	d.state = stItemLen
}
