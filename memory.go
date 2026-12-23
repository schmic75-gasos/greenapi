package main

import (
	"log"
	"math"
	"runtime/debug"
	"runtime/metrics"
	"sync"
)

// liveHeap vrátí velikost živé haldy po posledním úklidu. heap_mb zahrnuje i smetí, které čeká na úklid.
func liveHeap() uint64 {
	s := []metrics.Sample{{Name: "/gc/heap/live:bytes"}}
	metrics.Read(s)
	if s[0].Value.Kind() != metrics.KindUint64 {
		return 0
	}
	return s[0].Value.Uint64()
}
func memLimitMB() int64 {
	l := debug.SetMemoryLimit(-1)
	if l == math.MaxInt64 {
		return 0
	}
	return l >> 20
}

var memMu sync.Mutex
var memBefore int64 = -1

// shrinkMemory při předání provozu stáhne měkký limit paměti blízko živé haldy. Obě verze
// pak běží vedle sebe a nová smí mít celý limit. Limit nejde pod živou haldu se čtvrtinovou
// rezervou, jinak by úklid běžel pořád dokola a zpomalil dotazy, které stará verze ještě vyřizuje.
func shrinkMemory() {
	memMu.Lock()
	defer memMu.Unlock()
	cur := debug.SetMemoryLimit(-1)
	want := int64(liveHeap())*5/4 + 64<<20
	if cur == math.MaxInt64 || want >= cur {
		return
	}
	memBefore = cur
	debug.SetMemoryLimit(want)
	debug.FreeOSMemory()
	log.Printf("výměna verze: limit paměti staré verze %d → %d MB", cur>>20, want>>20)
}
func restoreMemory() {
	memMu.Lock()
	defer memMu.Unlock()
	if memBefore > 0 {
		debug.SetMemoryLimit(memBefore)
		memBefore = -1
	}
}
