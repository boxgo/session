package memory

// deadlineHeap 为每条设置了 DeletedAt 的会话保留一个位置，续期直接更新该位置。
type deadlineHeap []*entry

func (h deadlineHeap) Len() int { return len(h) }
func (h deadlineHeap) Less(i, j int) bool {
	return h[i].snapshot.DeletedAt.Before(h[j].snapshot.DeletedAt)
}
func (h deadlineHeap) Swap(i, j int) {
	h[i], h[j] = h[j], h[i]
	h[i].heapPos = i
	h[j].heapPos = j
}

func (h *deadlineHeap) Push(value any) {
	e := value.(*entry)
	e.heapPos = len(*h)
	*h = append(*h, e)
}

func (h *deadlineHeap) Pop() any {
	last := len(*h) - 1
	e := (*h)[last]
	(*h)[last] = nil
	*h = (*h)[:last]
	e.heapPos = -1
	return e
}
