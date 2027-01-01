//go:build darwin && cgo

package main

/*
#include <stdlib.h>
#include <stdint.h>

extern int compareSortIndices(uintptr_t, size_t, size_t);

static int compare_indices(void *ctx, const void *a, const void *b) {
    return compareSortIndices(*(uintptr_t *)ctx, *(const size_t *)a, *(const size_t *)b);
}

static void sort_indices(size_t *indices, size_t n, uintptr_t handle) {
    qsort_r(indices, n, sizeof(size_t), &handle, compare_indices);
}
*/
import "C"

import "runtime/cgo"

// Darwin's qsort permutes equal keys. Zsh exposes that order even
// in array expansions and glob subscripts like *(ol[1]). Sort indices so libc
// never receives Go strings or pointers to the comparison closure.
func sortWithTies[T any](values []T, compare func(T, T) int) {
	indices := make([]C.size_t, len(values))
	for i := range indices {
		indices[i] = C.size_t(i)
	}
	h := cgo.NewHandle(func(i, j int) int { return compare(values[i], values[j]) })
	defer h.Delete()
	C.sort_indices(&indices[0], C.size_t(len(indices)), C.uintptr_t(h))
	sorted := make([]T, len(values))
	for i, j := range indices {
		sorted[i] = values[j]
	}
	copy(values, sorted)
}

//export compareSortIndices
func compareSortIndices(h C.uintptr_t, i, j C.size_t) C.int {
	compare := cgo.Handle(h).Value().(func(int, int) int)
	return C.int(compare(int(i), int(j)))
}
