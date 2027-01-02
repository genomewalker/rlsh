package main

import "runtime"

// RANDOM follows the host rand() sequence. Keep it in the shell so
// command substitutions and pipeline stages inherit independent copies.
type shellRandom struct {
	State [31]uint32
	Index uint32
}

func (r *shellRandom) seed(seed uint32) {
	r.State[0] = seed
	if runtime.GOOS != "linux" {
		return
	}
	// glibc's default additive generator, with signed initialization.
	if seed == 0 {
		seed = 1
	}
	n := int64(int32(seed))
	r.State[0] = seed
	for i := 1; i < len(r.State); i++ {
		n = n * 16807 % 2147483647
		if n < 0 {
			n += 2147483647
		}
		r.State[i] = uint32(n)
	}
	r.Index = 3
	for i := 0; i < 10*len(r.State); i++ {
		r.next()
	}
}

func (r *shellRandom) next() int {
	if runtime.GOOS == "linux" {
		i := r.Index % 31
		r.State[i] += r.State[(i+28)%31]
		r.Index = (i + 1) % 31
		return int((r.State[i] >> 1) & 32767)
	}
	// Darwin's Park-Miller generator substitutes a fixed state for zero.
	n := r.State[0]
	if n == 0 {
		n = 123459876
	}
	r.State[0] = uint32(uint64(n) * 16807 % 2147483647)
	return int(r.State[0] & 32767)
}

func (m *machine) randomValue() string {
	return formatInteger(m.random.next(), integerBase(m.types["RANDOM"]))
}
