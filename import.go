package main

import (
	"bufio"
	"encoding/binary"
	"fmt"
	"io"
	"log"
	"os"
	"sort"
	"strings"
	"time"
)

func readFull(r io.Reader, b []byte) (int, error) { return io.ReadFull(r, b) }

// importPBF postaví segment v jednom průchodu. Paměť je omezená, vše velké jde přes disk.
func importPBF(pbf, data string, seq, ts int64, updates string, mem int) string {
	t0 := time.Now()
	dir := fmt.Sprintf("%s/seg-%d", data, time.Now().Unix())
	must(os.MkdirAll(dir, 0o755))
	nw := newNodeWriter(dir + "/node")
	srt := &ObjSorter{dir: dir, lim: mem}
	vals, keys := map[string]uint32{}, map[string]uint32{}
	count := func(o *Obj) {
		for _, t := range o.Tags {
			keys[t.K]++
			if len(t.V) > 2 && len(t.V) < 80 {
				vals[t.V]++
			}
		}
		for _, m := range o.Mem {
			vals[m.Role]++
		}
		if len(vals) > 1500000 {
			for k, v := range vals {
				if v < 2 {
					delete(vals, k)
				}
			}
		}
	}
	// Dočasný soubor cest podle ID kvůli geometrii relací
	wf, err := os.Create(dir + "/way.tmp")
	must(err)
	ww := bufio.NewWriterSize(wf, 1<<20)
	var wid []int64
	var woff []uint64
	var wpos uint64
	nway := 0
	var nodes *NodeStore
	var nc *NodeCursor
	var rels []*Obj
	var buf, lb []byte
	must(readPBF(pbf, func(objs []*Obj) error {
		for _, o := range objs {
			switch o.T {
			case NODE:
				if nodes != nil {
					panic("PBF není seřazené podle typu a ID")
				}
				nw.Add(o.ID, o.Pt)
				if len(o.Tags) == 0 {
					continue
				}
			case WAY:
				if nodes == nil {
					nw.Close()
					nodes, err = openNodes(dir + "/node")
					must(err)
					nc = nodes.cursor()
					log.Printf("uzly: %d za %s", nodes.n, time.Since(t0).Round(time.Second))
				}
				o.Pts = make([]Pt, len(o.Refs))
				for i, r := range o.Refs {
					o.Pts[i] = nc.get(r)
				}
				o.fixBox()
				if nway%64 == 0 {
					wid, woff = append(wid, o.ID), append(woff, wpos)
				}
				nway++
			case REL:
				count(o)
				rels = append(rels, o)
				continue
			}
			count(o)
			buf = o.encode(buf[:0], noDict)
			srt.Add(sortKey(o), buf)
			if o.T == WAY {
				lb = binary.AppendUvarint(lb[:0], uint64(len(buf)))
				ww.Write(lb)
				ww.Write(buf)
				wpos += uint64(len(lb) + len(buf))
			}
		}
		return nil
	}))
	must(ww.Flush())
	must(wf.Close())
	ways, err := mmap(dir + "/way.tmp")
	must(err)
	findWay := func(id int64, full bool) *Obj {
		i := sort.Search(len(wid), func(i int) bool { return wid[i] > id }) - 1
		if i < 0 {
			return nil
		}
		d := dec{b: ways, p: int(woff[i])}
		for k := 0; k < 64 && d.p < len(ways); k++ {
			n := int(d.u())
			r := dec{b: ways[d.p : d.p+n]}
			var o Obj
			r.head(&o)
			if o.ID == id {
				if full {
					return decode(r.b, noDict)
				}
				return &o
			}
			if o.ID > id {
				return nil
			}
			d.p += n
		}
		return nil
	}
	log.Printf("cesty: %d, relace: %d za %s", nway, len(rels), time.Since(t0).Round(time.Second))
	rbox := map[int64]Box{}
	var adm []*Obj
	for pass := 0; pass < 3; pass++ { // relace mohou obsahovat relace
		for _, o := range rels {
			b := emptyBox()
			for _, m := range o.Mem {
				switch m.T {
				case NODE:
					b.add(nc.get(m.ID))
				case WAY:
					if w := findWay(m.ID, false); w != nil {
						b.union(w.Box)
					}
				case REL:
					if x, ok := rbox[m.ID]; ok {
						b.union(x)
					}
				}
			}
			o.Box, rbox[o.ID] = b, b
		}
	}
	for _, o := range rels {
		if isAdmin(o) > 0 {
			adm = append(adm, o)
		}
		buf = o.encode(buf[:0], noDict)
		srt.Add(sortKey(o), buf)
	}
	ad := newAdmins(adm, func(id int64) []Pt {
		if w := findWay(id, true); w != nil {
			return w.Pts
		}
		return nil
	})
	log.Printf("správní území: %d za %s", len(ad.list), time.Since(t0).Round(time.Second))
	rels, rbox, wid, woff = nil, nil, nil, nil
	os.Remove(dir + "/way.tmp")
	w := newSegWriter(dir, makeDict(keys, vals), ad.city, mem/2)
	keys, vals = nil, nil
	srt.Each(func(b []byte) { w.Add(decode(b, noDict)) })
	log.Printf("objekty: %d za %s", w.n, time.Since(t0).Round(time.Second))
	w.Close(Meta{Seq: seq, Time: ts, Nodes: nodes.n, Built: time.Now().Unix(), Source: pbf, UpdatesURL: updates})
	log.Printf("hotovo za %s: %s", time.Since(t0).Round(time.Second), dir)
	return dir
}

func makeDict(keys, vals map[string]uint32) *Dict {
	top := func(m map[string]uint32, least uint32, n int) []string {
		var l []string
		for k, v := range m {
			if v >= least {
				l = append(l, k)
			}
		}
		sort.Slice(l, func(i, j int) bool { return m[l[i]] > m[l[j]] || m[l[i]] == m[l[j]] && l[i] < l[j] })
		l = l[:min(len(l), n)]
		for i := range l {
			l[i] = strings.Clone(l[i])
		}
		return l
	}
	d := &Dict{Keys: top(keys, 1, 1<<20), Vals: top(vals, 4, 400000)}
	d.index()
	return d
}
