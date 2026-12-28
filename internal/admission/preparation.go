package admission

import "container/heap"

// Only uploads and decodes need a completion reserve. Index their current
// plans under the manager lock so a shrink or departure cannot leave a stale
// maximum. One pointer per preparing ticket, no scans on the request path.
type bodyHeap []*Ticket

func (h bodyHeap) Len() int { return len(h) }
func (h bodyHeap) Less(i, j int) bool {
	a, b := h[i].plan, h[j].plan
	return a.Held+a.Growth > b.Held+b.Growth
}
func (h bodyHeap) Swap(i, j int) {
	h[i], h[j] = h[j], h[i]
	h[i].bodyIndex, h[j].bodyIndex = i, j
}
func (h *bodyHeap) Push(v any) {
	t := v.(*Ticket)
	t.bodyIndex = len(*h)
	*h = append(*h, t)
}
func (h *bodyHeap) Pop() any {
	last := len(*h) - 1
	t := (*h)[last]
	(*h)[last] = nil
	*h = (*h)[:last]
	t.bodyIndex = -1
	return t
}
func (h bodyHeap) largest() int64 {
	if len(h) == 0 {
		return 0
	}
	p := h[0].plan
	return p.Held + p.Growth
}

func (m *Manager) trackBody(t *Ticket, previous Phase, old Plan) {
	before, after := preparing(previous), preparing(t.phase)
	if !before && !after {
		return
	}
	if before {
		m.preparing -= old.Held + old.Growth
	}
	if after {
		m.preparing += t.plan.Held + t.plan.Growth
	}
	switch {
	case !before:
		heap.Push(&m.pendingBodies, t)
	case !after:
		heap.Remove(&m.pendingBodies, t.bodyIndex)
	case old.Held+old.Growth != t.plan.Held+t.plan.Growth:
		heap.Fix(&m.pendingBodies, t.bodyIndex)
	}
}
