package main

import (
	"maps"
	"os"
	"os/exec"
	"testing"
)

// Průběžné statistiky po skutečných minutových změnách musí být stejné jako spočítané od nuly nad sloučenými daty.
func TestStatsIncremental(t *testing.T) {
	src := os.Getenv("GREEN_DATA")
	if src == "" {
		t.Skip("GREEN_DATA není nastaveno")
	}
	dir := t.TempDir()
	if out, err := exec.Command("cp", "-r", src+"/.", dir).CombinedOutput(); err != nil {
		t.Fatal(string(out))
	}
	s, err := openStore(dir)
	must(err)
	if len(s.delta) < 100 {
		t.Fatal("data nemají dost změn, test by nic neověřil")
	}
	s.buildStats(4)
	a := s.stats.Load()
	must(s.compact())
	if len(s.delta) != 0 {
		t.Fatal("sloučení nechalo změny v živé vrstvě")
	}
	b := newStats(s)
	b.allow = a.allow

	b.scanSegment(s, s.seg, s.adm, 4)
	if n := a.diff(b); n > 0 {
		t.Errorf("%d hodnot se liší z %d", n, len(b.v))
	}
	for k, v := range b.keys {
		if a.keys[k] == nil || a.keys[k].N != v.N {
			t.Errorf("klíč %s: %v, od nuly %v", k, a.keys[k], v.N)
		}
	}
	if !maps.Equal(a.pairs, b.pairs) {
		t.Error("počty tagů se liší")
	}
	t.Logf("shodných %d hodnot, %d klíčů, %d tagů", len(b.v), len(b.keys), len(b.pairs))
}
