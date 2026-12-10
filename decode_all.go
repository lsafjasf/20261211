package sls

import "io"

// List is one accepted list. Items contain independent byte slices.
type List struct {
	Items [][]byte
}

// Problem describes a rejected list. Items is the number of item events that
// were observed before the error; no partial list is included in accepted
// output.
type Problem struct {
	List  uint64
	Kind  ErrorKind
	Items uint32
}

// DecodeAll decodes a complete byte slice. It never returns error lists as
// legal lists, and lists following a recoverable error remain in Lists.
func DecodeAll(data []byte, limits Limits) ([]List, []Problem) {
	var (
		lists    []List
		problems []Problem
		current  [][]byte
	)
	dec := NewDecoder(func(e Event) error {
		switch e.Type {
		case EventListStart:
			current = nil
		case EventItem:
			item := append([]byte{}, e.Item...)
			current = append(current, item)
		case EventListEnd:
			if e.Err == ErrNone {
				lists = append(lists, List{Items: current})
			} else {
				problems = append(problems, Problem{
					List:  e.List,
					Kind:  e.Err,
					Items: uint32(len(current)),
				})
			}
			current = nil
		}
		return nil
	}, limits)
	_ = dec.Feed(data)
	_ = dec.Finish()
	return lists, problems
}

// DecodeReader decodes an io.Reader using a bounded, reused transfer buffer.
// It does not retain the whole input.
func DecodeReader(r io.Reader, limits Limits) ([]List, []Problem, error) {
	return DecodeReaderSize(r, limits, 64<<10)
}

// DecodeReaderSize is DecodeReader with an explicit transfer buffer size.
func DecodeReaderSize(r io.Reader, limits Limits, bufSize int) ([]List, []Problem, error) {
	if bufSize <= 0 {
		bufSize = 64 << 10
	}
	var (
		lists    []List
		problems []Problem
		current  [][]byte
	)
	dec := NewDecoder(func(e Event) error {
		switch e.Type {
		case EventListStart:
			current = nil
		case EventItem:
			current = append(current, append([]byte{}, e.Item...))
		case EventListEnd:
			if e.Err == ErrNone {
				lists = append(lists, List{Items: current})
			} else {
				problems = append(problems, Problem{
					List:  e.List,
					Kind:  e.Err,
					Items: uint32(len(current)),
				})
			}
			current = nil
		}
		return nil
	}, limits)
	buf := make([]byte, bufSize)
	for {
		n, err := r.Read(buf)
		if n > 0 {
			if ferr := dec.Feed(buf[:n]); ferr != nil {
				return nil, nil, ferr
			}
		}
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, nil, err
		}
	}
	if err := dec.Finish(); err != nil {
		return nil, nil, err
	}
	return lists, problems, nil
}
