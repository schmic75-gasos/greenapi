package main

import (
	"encoding/json"
	"fmt"
	"os"
	"regexp"
	"slices"
	"testing"
)

func TestTopology(t *testing.T) {
	road := func(id int64, refs []int64, pts []Pt, tags ...Tag) *Obj {
		o := &Obj{T: WAY, ID: id, Refs: refs, Pts: pts, Tags: append(tags, Tag{"highway", "residential"})}
		o.fixBox()
		return o
	}
	o := Pt{500000000, 140000000}
	at := func(n, e int32) Pt { return Pt{o.Lat + n*90, o.Lon + e*140} } // zhruba metry
	main := road(1, []int64{1, 2, 3}, []Pt{at(0, -100), at(0, 0), at(0, 100)})
	for _, c := range []struct {
		name string
		w    *Obj
		want string
	}{
		{"křížení bez uzlu", road(2, []int64{10, 11}, []Pt{at(-50, 30), at(50, 30)}), "crossing 1 2"},
		{"křížení přes most", road(2, []int64{10, 11}, []Pt{at(-50, 30), at(50, 30)}, Tag{"bridge", "yes"}), ""},
		{"křížení ve společném uzlu", road(2, []int64{10, 2, 11}, []Pt{at(-50, 0), at(0, 0), at(50, 0)}), ""},
		{"konec metr od silnice", road(2, []int64{10, 11}, []Pt{at(50, 30), at(1, 30)}), "gap 2 1"},
		{"konec deset metrů od silnice", road(2, []int64{10, 11}, []Pt{at(50, 30), at(10, 30)}), ""},
		{"napojená cesta", road(2, []int64{10, 2}, []Pt{at(50, 0), at(0, 0)}), ""},
		{"slepá ulice se závorou", road(2, []int64{10, 99}, []Pt{at(50, 30), at(1, 30)}), ""},
		{"uzavřený okruh", road(2, []int64{10, 11, 12, 10}, []Pt{at(50, 30), at(60, 40), at(70, 30), at(50, 30)}), ""},
	} {
		var got []string
		topology([]*Obj{main, c.w}, func(id int64) *Obj {
			if id == 99 {
				return &Obj{Tags: []Tag{{"barrier", "gate"}}}
			}
			return nil
		}, func(k string, a, b *Obj, p Pt, d float64) { got = append(got, fmt.Sprint(k, " ", a.ID, " ", b.ID)) })
		if len(got) > 1 || c.want != "" && !slices.Equal(got, []string{c.want}) || c.want == "" && len(got) > 0 {
			t.Errorf("%s: %v, čekám %q", c.name, got, c.want)
		}
	}
}

// Každá adresa serveru musí být v dokumentaci a naopak.
func TestDocsComplete(t *testing.T) {
	src, err := os.ReadFile("http.go")
	must(err)
	routes, docs, used := map[string]bool{}, map[string]bool{}, map[string]bool{}
	for _, m := range regexp.MustCompile(`m\.HandleFunc\("(/[^"]+)", sv\.(?:api|health)`).FindAllStringSubmatch(string(src), -1) {
		routes[m[1]] = true
	}
	for _, d := range apiDocs() {
		docs[d.Path] = true
		if d.Title == "" || d.Desc == "" || d.Example == "" {
			t.Errorf("%s nemá popis nebo příklad", d.Path)
		}
	}
	for p := range docs {
		r := p
		for _, pre := range []string{"/route/v1/", "/api/4/"} {
			if len(p) > len(pre) && p[:len(pre)] == pre {
				r = pre
			}
		}
		if !routes[r] {
			t.Errorf("dokumentace popisuje %s, server ji nezná", p)
		}
		used[r] = true
	}
	for p := range routes {
		if !used[p] {
			t.Errorf("%s chybí v dokumentaci", p)
		}
	}
	if o, err := openAPI(Params{}, nil); err != nil {
		t.Error(err)
	} else if _, err := json.Marshal(o); err != nil {
		t.Error(err)
	}
}
