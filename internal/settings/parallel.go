package settings

import "sync/atomic"

// Parallelism is shared across tabs. Each batch snapshots its own limit.
type Parallelism struct {
	count atomic.Int64
}

func (p *Parallelism) Limit() int {
	if p != nil {
		if n := p.count.Load(); n > 0 {
			return int(n)
		}
	}
	return 4
}

func (p *Parallelism) Set(n int) {
	p.count.Store(int64(n))
}
