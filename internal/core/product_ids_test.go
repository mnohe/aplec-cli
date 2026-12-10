package core

import (
	"bytes"
	"errors"
	"io"
	"strings"
	"testing"
)

func TestProductIDAllocationCollisionsAndWidth(t *testing.T) {
	s := Snapshot{ProductID: "LONGPRODUCT123", IssuedTaskIDs: map[string]bool{"LONGPRODUCT123-010203": true}}
	id, err := allocateTaskID(s, bytes.NewReader([]byte{1, 2, 3, 4, 5, 6}))
	if err != nil || id != "LONGPRODUCT123-040506" {
		t.Fatalf("collision retry: %s %v", id, err)
	}
	if _, err := allocateTaskID(s, bytes.NewReader(nil)); !errors.Is(err, io.EOF) {
		t.Fatalf("entropy failure hidden: %v", err)
	}
	if _, err := allocateTaskID(s, bytes.NewReader(bytes.Repeat([]byte{1, 2, 3}, 64))); err == nil {
		t.Fatal("unbounded collision source accepted")
	}
	for _, id := range []string{"LONGPRODUCT123-000000", "LONGPRODUCT123-0ABCDEF", "LONGPRODUCT123-" + strings.Repeat("A", 80)} {
		if !NativeTaskID(id, s.ProductID) {
			t.Fatal("valid product identity rejected", id)
		}
	}
	for _, id := range []string{"LONGPRODUCT123-ABCD", "LONGPRODUCT123-G00000", "LONGPRODUCT123-abcdef", "OTHERPRODUCT-000000"} {
		if NativeTaskID(id, s.ProductID) {
			t.Fatal("invalid product identity accepted", id)
		}
	}
}

func TestProductIDAllocationExpansionThreshold(t *testing.T) {
	for _, fixture := range []struct {
		counts map[int]uint64
		want   int
	}{
		{map[int]uint64{}, 6},
		{map[int]uint64{6: 4_194_303}, 6},
		{map[int]uint64{6: 4_194_304}, 7},
		{map[int]uint64{6: 4_194_304, 7: 67_108_863}, 7},
		{map[int]uint64{6: 4_194_304, 7: 67_108_864}, 8},
		{map[int]uint64{7: 67_108_864}, 6},
	} {
		if got := taskIDWidth(fixture.counts); got != fixture.want {
			t.Fatalf("%v: width %d, want %d", fixture.counts, got, fixture.want)
		}
	}
}
