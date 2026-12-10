package sls

import "fmt"

// ErrorKind classifies a malformed list. ErrNone is the zero value and means
// that the list was accepted.
type ErrorKind uint8

const (
	ErrNone ErrorKind = iota
	// ErrMissingTerminator: the complete body was read, but the sentinel was
	// absent. At EOF this is distinct from a partial sentinel, which is
	// ErrTruncatedTail. If the next frame starts where the sentinel belongs,
	// the next frame is replayed rather than consumed.
	ErrMissingTerminator
	// ErrDuplicateTerminator: one or more complete sentinels followed the
	// first sentinel of a list.
	ErrDuplicateTerminator
	// ErrTruncatedTail: the stream ended in the middle of a frame field,
	// item payload, body, or sentinel.
	ErrTruncatedTail
	// ErrBadMagic: bytes outside a frame did not start with Magic.
	ErrBadMagic
	// ErrListTooLarge: body_len exceeded MaxBodyBytes.
	ErrListTooLarge
	// ErrItemTooLarge: an item length exceeded MaxItemBytes.
	ErrItemTooLarge
	// ErrTooManyItems: the list contained more than MaxItems strings.
	ErrTooManyItems
	// ErrBodyMismatch: item framing did not consume body_len exactly.
	ErrBodyMismatch
)

func (k ErrorKind) String() string {
	switch k {
	case ErrNone:
		return "none"
	case ErrMissingTerminator:
		return "missing_terminator"
	case ErrDuplicateTerminator:
		return "duplicate_terminator"
	case ErrTruncatedTail:
		return "truncated_tail"
	case ErrBadMagic:
		return "bad_magic"
	case ErrListTooLarge:
		return "list_too_large"
	case ErrItemTooLarge:
		return "item_too_large"
	case ErrTooManyItems:
		return "too_many_items"
	case ErrBodyMismatch:
		return "body_mismatch"
	default:
		return fmt.Sprintf("error_kind_%d", uint8(k))
	}
}

// EventType identifies the three incremental decoder events.
type EventType uint8

const (
	// EventListStart opens list List. Item events may follow.
	EventListStart EventType = iota
	// EventItem carries one string. Item is valid only during the handler call.
	EventItem
	// EventListEnd closes list List. Err is ErrNone for an accepted list.
	EventListEnd
)

// Event is delivered synchronously by Decoder.Feed and Decoder.Finish.
type Event struct {
	Type      EventType
	List      uint64
	Item      []byte
	ItemIndex uint32
	Err       ErrorKind
}

// Handler consumes events. Returning an error stops the current Feed/Finish
// call and is returned to the caller. The decoder remains usable.
type Handler func(Event) error
