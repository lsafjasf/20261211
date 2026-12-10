package timerreconfig

// timerHeap stores entry indices rather than entries, keeping the heap small
// and stable when the entry slice grows.
type timerHeap struct {
	indices []uint32
	entries *[]Entry
}

func (h *timerHeap) Len() int { return len(h.indices) }

func (h *timerHeap) Less(i, j int) bool {
	a := h.entryAt(int(h.indices[i]))
	b := h.entryAt(int(h.indices[j]))
	if a.deadline != b.deadline {
		return a.deadline < b.deadline
	}
	return h.indices[i] < h.indices[j]
}

func (h *timerHeap) Swap(i, j int) {
	h.indices[i], h.indices[j] = h.indices[j], h.indices[i]
}

func (h *timerHeap) entryAt(i int) *Entry { return &(*h.entries)[i] }

func (h *timerHeap) init(entries *[]Entry, capacity int) {
	h.entries = entries
	h.indices = make([]uint32, 0, capacity)
}

func (h *timerHeap) push(index uint32) {
	h.indices = append(h.indices, index)
	h.siftUp(len(h.indices) - 1)
}

func (h *timerHeap) pop() uint32 {
	n := len(h.indices)
	index := h.indices[0]
	n--
	if n > 0 {
		h.indices[0] = h.indices[n]
		h.siftDown(0, n)
	}
	h.indices = h.indices[:n]
	return index
}

func (h *timerHeap) removeAt(position int) {
	n := len(h.indices)
	n--
	if position != n {
		h.indices[position] = h.indices[n]
		if !h.siftDown(position, n) {
			h.siftUp(position)
		}
	}
	h.indices = h.indices[:n]
}

func (h *timerHeap) siftUp(i int) {
	for i > 0 {
		parent := (i - 1) / 2
		if !h.Less(i, parent) {
			return
		}
		h.Swap(i, parent)
		i = parent
	}
}

func (h *timerHeap) siftDown(i, n int) bool {
	start := i
	for {
		left := 2*i + 1
		if left >= n {
			break
		}
		smallest := left
		if right := left + 1; right < n && h.Less(right, left) {
			smallest = right
		}
		if !h.Less(smallest, i) {
			break
		}
		h.Swap(i, smallest)
		i = smallest
	}
	return i > start
}
