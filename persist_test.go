package main

import (
	"math/rand"
	"os"
	"slices"
	"testing"
)

// Uložená a znovu načtená síť i statistiky musí po doplnění změn odpovídat původním.
func TestSnapshot(t *testing.T) {
	s := openTest(t)
	s.buildStats(4)
	dir := t.TempDir()
	half := s.seq - 600 // jako by se uložilo dřív a změny přišly potom
	old := s.graph.net.Load()
	must(old.save(dir+"/g", s.seq, false))
	n, seq, err := loadNet(dir+"/g", false)
	must(err)
	if seq != s.seq || len(n.leaves) != len(old.leaves) {
		t.Fatal("síť se načetla neúplná")
	}
	for i, l := range old.leaves {
		m := n.leaves[i]
		if !slices.Equal(l.ids, m.ids) || !slices.Equal(l.edges, m.edges) || !slices.Equal(l.cross, m.cross) || !slices.Equal(l.ways, m.ways) || !slices.Equal(l.first, m.first) || !slices.Equal(l.attr, m.attr) || l.plain != m.plain {
			t.Fatalf("buňka %d se po načtení liší", i)
		}
	}
	for l := 1; l <= levels3; l++ {
		for i, c := range old.cells[l] {
			for p := range c.d {
				if !slices.Equal(c.d[p], n.cells[l][i].d[p]) {
					t.Fatalf("průchody %d/%d se liší", l, i)
				}
			}
		}
	}
	g := &Graph{}
	g.net.Store(n)
	g.update(s, s.changesSince(half)) // opakované zapracování změn nesmí nic pokazit
	s.graph = g
	compare(t, s, 60, rand.New(rand.NewSource(5)))
	a := s.stats.Load()
	must(a.save(dir + "/s"))
	must(s.loadStats(dir + "/s"))
	if d := a.diff(s.stats.Load()); d > 0 {
		t.Errorf("statistiky se po načtení liší v %d hodnotách", d)
	}
	if b, _ := os.ReadFile(dir + "/g"); len(b) > 100 {
		b[12] ^= 1
		os.WriteFile(dir+"/x", b, 0o644)
		if _, _, err := loadNet(dir+"/x", false); err == nil {
			t.Error("síť z jiné verze se neměla načíst")
		}
	}
}

func TestVersionIgnoresComments(t *testing.T) {
	a := []byte("package x\n\n// komentář\nfunc f() int { return 1 }\n")
	b := []byte("package x\nfunc f() int {\n\treturn 1 // jiný komentář\n}\n")
	c := []byte("package x\nfunc f() int { return 2 }\n")
	if version(a) != version(b) {
		t.Error("komentáře a formátování nemají měnit otisk")
	}
	if version(a) == version(c) {
		t.Error("změna kódu má změnit otisk")
	}
	if !statsOK(rawVersion(srcStats)) || !statsOK(statsVersion()) || statsOK("jiná") {
		t.Error("statistiky mají přijmout starý i nový otisk a nic jiného")
	}
}
