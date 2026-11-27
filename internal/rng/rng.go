// Package rng is a small, self-contained random source. The standard library
// generators may change between Go releases; timelines must not.
package rng

import "math"

// Source is a splitmix64 generator.
type Source struct{ state uint64 }

// New returns a source for the given seed and stream labels. Each
// (seed, labels) pair gives an independent, reproducible stream, so adding a
// node never changes the events of the other nodes.
func New(seed uint64, labels ...string) *Source {
	h := uint64(14695981039346656037) // FNV-1a offset basis
	for _, l := range labels {
		for i := 0; i < len(l); i++ {
			h ^= uint64(l[i])
			h *= 1099511628211
		}
		h ^= 0xff
		h *= 1099511628211
	}
	s := &Source{state: seed ^ h}
	s.Uint64()
	return s
}

// Uint64 returns the next value.
func (s *Source) Uint64() uint64 {
	s.state += 0x9e3779b97f4a7c15
	z := s.state
	z = (z ^ (z >> 30)) * 0xbf58476d1ce4e5b9
	z = (z ^ (z >> 27)) * 0x94d049bb133111eb
	return z ^ (z >> 31)
}

// Float64 returns a value in [0, 1).
func (s *Source) Float64() float64 {
	return float64(s.Uint64()>>11) / (1 << 53)
}

// Exp returns an exponentially distributed value with the given mean.
func (s *Source) Exp(mean float64) float64 {
	return -mean * math.Log(1-s.Float64())
}
