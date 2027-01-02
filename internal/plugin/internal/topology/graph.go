// Package topology orders plugin lifecycle waves independently of the registry.
package topology

import (
	"slices"
	"strings"
)

// Order uses byte radix ordering for wide waves, keeping traversal linear
// in the ID bytes plus edges. Small buckets use a bounded comparison sort.
func Order[T any](wave []T, key func(T) string) {
	if len(wave) < 2 {
		return
	}
	type bucket struct {
		items []T
		pos   int
	}
	var scratch []T
	stack := []bucket{{wave, 0}}
	for len(stack) > 0 {
		cur := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		items, pos := cur.items, cur.pos
		if len(items) <= 32 {
			slices.SortFunc(items, func(a, b T) int { return strings.Compare(key(a), key(b)) })
			continue
		}
		if scratch == nil {
			scratch = make([]T, len(wave))
		}
		// End-of-key sorts before every byte, including NUL.
		index := func(key string) int {
			if len(key) == pos {
				return 0
			}
			return int(key[pos]) + 1
		}
		var ends [257]int
		for _, item := range items {
			ends[index(key(item))]++
		}
		total := 0
		for i, n := range ends {
			ends[i] = total
			total += n
		}
		for _, item := range items {
			i := index(key(item))
			scratch[ends[i]] = item
			ends[i]++
		}
		copy(items, scratch)
		for i := 1; i < len(ends); i++ {
			lo, hi := ends[i-1], ends[i]
			if hi-lo > 1 {
				stack = append(stack, bucket{items[lo:hi], pos + 1})
			}
		}
	}
}

// Graph contains only required edges to the currently published provider.
type Graph struct {
	consumers map[string][]string
	providers map[string][]string
}

func New() *Graph {
	return &Graph{consumers: make(map[string][]string), providers: make(map[string][]string)}
}

func (g *Graph) Require(consumer, provider string) {
	g.consumers[provider] = append(g.consumers[provider], consumer)
	g.providers[consumer] = append(g.providers[consumer], provider)
}

// DisposalOrder expands the initial set to include all its consumers, then
// removes leaves first. Ties and any cyclic residue use reverse ID order.
func (g *Graph) DisposalOrder(seeds []string) []string {
	if len(seeds) == 0 {
		return nil
	}
	remaining := make(map[string]int, len(seeds))
	var wave []string
	queue := seeds
	for i := 0; i < len(queue); i++ {
		id := queue[i]
		if _, seen := remaining[id]; seen {
			continue
		}
		remaining[id] = len(g.consumers[id])
		if remaining[id] == 0 {
			wave = append(wave, id)
		}
		queue = append(queue, g.consumers[id]...)
	}
	order := make([]string, 0, len(remaining))
	for len(remaining) > 0 {
		if len(wave) == 0 {
			for id := range remaining {
				wave = append(wave, id)
			}
		}
		Order(wave, func(id string) string { return id })
		for i := len(wave) - 1; i >= 0; i-- {
			order = append(order, wave[i])
			delete(remaining, wave[i])
		}
		var next []string
		for _, consumer := range wave {
			for _, id := range g.providers[consumer] {
				if n, ok := remaining[id]; ok {
					remaining[id] = n - 1
					if n == 1 {
						next = append(next, id)
					}
				}
			}
		}
		wave = next
	}
	return order
}
