package reconnect

import (
	"math/rand"
	"time"
)

type Policy struct {
	base   time.Duration
	max    time.Duration
	jitter float64
	rand   *rand.Rand
}

func NewPolicy(base, max time.Duration, jitter float64, rnd *rand.Rand) *Policy {
	if base <= 0 {
		base = time.Second
	}
	if max < base {
		max = base
	}
	if jitter < 0 {
		jitter = 0
	}
	if rnd == nil {
		rnd = rand.New(rand.NewSource(time.Now().UnixNano()))
	}
	return &Policy{base: base, max: max, jitter: jitter, rand: rnd}
}

func (p *Policy) Duration(attempt int) time.Duration {
	if attempt < 0 {
		attempt = 0
	}
	d := p.base
	for i := 0; i < attempt; i++ {
		d *= 2
		if d >= p.max {
			d = p.max
			break
		}
	}
	if p.jitter == 0 {
		return d
	}

	window := p.jitter * float64(d)
	min := float64(d) - window
	max := float64(d) + window
	jittered := min + p.rand.Float64()*(max-min)
	if jittered < float64(time.Millisecond) {
		jittered = float64(time.Millisecond)
	}
	return time.Duration(jittered)
}
