package main

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"log"
	"os"
	"slices"
	"sort"
	"strings"
	"sync/atomic"
	"time"
)

// Jméno posledního autora není u objektu, ale jednou u sady změn. Soubor je seřazený: sada << 24 | pořadí jména.
type Users struct {
	a     []uint64
	Names []string `json:"names"`
	UIDs  []int64  `json:"uids"`
	Seq   int64    `json:"seq"`
	by    map[string]uint32
	fill  map[int64]string
}

func openUsers(dir string) *Users {
	b, err := os.ReadFile(dir + "/users.json")
	if err != nil {
		return nil
	}
	u := &Users{by: map[string]uint32{}, fill: map[int64]string{}}
	if json.Unmarshal(b, u) != nil {
		return nil
	}
	m, err := mmap(dir + "/users.dat")
	if err != nil {
		return nil
	}
	u.a = asU64(m)
	for i, n := range u.Names {
		u.by[n] = uint32(i)
	}
	if b, err = os.ReadFile(dir + "/users.fill.json"); err == nil {
		json.Unmarshal(b, &u.fill)
	}
	return u
}
func (s *Store) user(cs int64) string {
	if n := s.contrib.user(cs); n != "" {
		return n
	}
	u := s.users.Load()
	if u == nil || cs <= 0 {
		return ""
	}
	if n, ok := u.fill[cs]; ok {
		return n
	}
	i := sort.Search(len(u.a), func(i int) bool { return u.a[i]>>24 >= uint64(cs) })
	if i < len(u.a) && u.a[i]>>24 == uint64(cs) {
		return u.Names[u.a[i]&(1<<24-1)]
	}
	return ""
}
func (s *Store) uid(name string) int64 {
	if u := s.users.Load(); u != nil {
		if i, ok := u.by[name]; ok {
			return u.UIDs[i]
		}
	}
	return 0
}

// changesets vyjmenuje sady změn daných lidí. Hledání podle autora pak jen porovnává čísla.
func (s *Store) changesets(names map[string]bool, uids map[int64]bool) map[int64]bool {
	out := map[int64]bool{}
	u := s.users.Load()
	if u == nil {
		return nil
	}
	want := map[uint32]bool{}
	for i, n := range u.Names {
		if names[n] || uids[u.UIDs[i]] {
			want[uint32(i)] = true
			names[n] = true
		}
	}
	for _, x := range u.a {
		if want[uint32(x&(1<<24-1))] {
			out[int64(x>>24)] = true
		}
	}
	for c, n := range u.fill {
		if names[n] {
			out[c] = true
		}
	}
	s.contrib.mu.RLock()
	for c, n := range s.contrib.cs {
		if names[n] {
			out[c] = true
		}
	}
	s.contrib.mu.RUnlock()
	return out
}

// importUsers vytáhne z PBF jen dvojice sada změn a autor. Běží jako samostatný proces, aby nezatížil server.
func importUsers(pbf, dir string, seq int64) {
	t0 := time.Now()
	type row struct {
		cs, uid int64
		name    string
	}
	idx, seen := map[int64]uint32{}, map[int64]uint32{}
	u := &Users{Seq: seq}
	must(readBlocks(pbf, func(body []byte) (out []row, err error) {
		last := int64(-1)
		err = pbfAuthors(body, func(cs, uid int64, name string) {
			if cs != last && cs > 0 {
				out = append(out, row{cs, uid, name})
				last = cs
			}
		})
		return
	}, func(rs []row) error {
		for _, r := range rs {
			if _, ok := seen[r.cs]; ok {
				continue
			}
			i, ok := idx[r.uid]
			if !ok {
				i = uint32(len(u.Names))
				idx[r.uid] = i
				u.Names, u.UIDs = append(u.Names, strings.Clone(r.name)), append(u.UIDs, r.uid)
			}
			seen[r.cs] = i
		}
		return nil
	}))
	a := make([]uint64, 0, len(seen))
	for cs, i := range seen {
		a = append(a, uint64(cs)<<24|uint64(i))
	}
	slices.Sort(a)
	must(writeU64(dir+"/users.dat.new", a))
	must(os.Rename(dir+"/users.dat.new", dir+"/users.dat"))
	b, _ := json.Marshal(u)
	must(os.WriteFile(dir+"/users.json.new", b, 0o644))
	must(os.Rename(dir+"/users.json.new", dir+"/users.json"))
	log.Printf("autoři: %d lidí, %d sad změn za %s", len(u.Names), len(a), time.Since(t0).Round(time.Second))
}

// keepUsers počká na soubor s autory a doplní dobu mezi ním a začátkem vlastního sběru.
func (s *Store) keepUsers() {
	for s.users.Load() == nil {
		u := openUsers(s.dir)
		if u == nil {
			time.Sleep(30 * time.Second)
			continue
		}
		s.contrib.mu.RLock()
		to := s.contrib.first
		s.contrib.mu.RUnlock()
		if to == 0 {
			to = s.seq + 1
		}
		if len(u.fill) == 0 && u.Seq > 0 && to-u.Seq < 5000 {
			src := s.seg.Meta.UpdatesURL
			for n := u.Seq; n < to; n++ {
				b, err := fetch(src + "/" + seqPath(n) + ".osc.gz")
				if err != nil {
					continue
				}
				if z, err := gzip.NewReader(bytes.NewReader(b)); err == nil {
					if ed, err := parseOSC(z); err == nil {
						for _, e := range ed {
							if e.User != "" {
								u.fill[e.O.CS] = e.User
							}
						}
					}
				}
			}
			if b, err := json.Marshal(u.fill); err == nil {
				os.WriteFile(s.dir+"/users.fill.json", b, 0o644)
			}
		}
		s.users.Store(u)
		atomic.AddInt64(&s.gen, 1) // odpovědi v mezipaměti ještě jména nemají
		log.Printf("jména autorů připravená: %d lidí, doplněno %d sad", len(u.Names), len(u.fill))
	}
}

// pbfAuthors čte z bloku jen autory cest, relací a uzlů s tagy.
func pbfAuthors(blob []byte, fn func(cs, uid int64, name string)) error {
	raw, err := pbfRaw(blob)
	if err != nil {
		return err
	}
	var str [][]byte
	var groups [][]byte
	p := pb{dec{b: raw}}
	for p.more() {
		switch n, w := p.tag(); n {
		case 1:
			s := pb{dec{b: p.bytes()}}
			for s.more() {
				s.tag()
				str = append(str, s.bytes())
			}
		case 2:
			groups = append(groups, p.bytes())
		default:
			p.skip(w)
		}
	}
	for _, g := range groups {
		q := pb{dec{b: g}}
		for q.more() {
			n, w := q.tag()
			switch n {
			case 2:
				var cs, uid, sid, kv []int64
				d := pb{dec{b: q.bytes()}}
				for d.more() {
					switch k, w := d.tag(); k {
					case 5:
						i := pb{dec{b: d.bytes()}}
						for i.more() {
							switch k, w := i.tag(); k {
							case 3:
								cs = packed(i.bytes(), true)
							case 4:
								uid = packed(i.bytes(), true)
							case 5:
								sid = packed(i.bytes(), true)
							default:
								i.skip(w)
							}
						}
					case 10:
						kv = packed(d.bytes(), false)
					default:
						d.skip(w)
					}
				}
				var c, u, s int64
				k := 0
				for i := range cs {
					if i >= len(uid) || i >= len(sid) {
						break
					}
					c, u, s = c+cs[i], u+uid[i], s+sid[i]
					tagged := k < len(kv) && kv[k] != 0
					for k < len(kv) && kv[k] != 0 {
						k += 2
					}
					k++
					if tagged {
						fn(c, u, string(str[s]))
					}
				}
			case 3, 4:
				d := pb{dec{b: q.bytes()}}
				for d.more() {
					k, w := d.tag()
					if k != 4 {
						d.skip(w)
						continue
					}
					var c, u, s int64
					i := pb{dec{b: d.bytes()}}
					for i.more() {
						switch k, w := i.tag(); k {
						case 3:
							c = int64(i.u())
						case 4:
							u = int64(i.u())
						case 5:
							s = int64(i.u())
						default:
							i.skip(w)
						}
					}
					fn(c, u, string(str[s]))
				}
			default:
				q.skip(w)
			}
		}
	}
	return nil
}

// rawMeta přečte verzi, čas a sadu změn bez rozbalení objektu.
func rawMeta(b []byte) (ts, cs int64) {
	d := dec{b: b, p: 1}
	d.u()
	k := 4
	if b[0] == NODE {
		k = 2
	}
	for ; k > 0; k-- {
		d.u()
	}
	for n := 2 * int(d.u()); n > 0; n-- {
		d.str()
	}
	d.u()
	return d.i() + tsBase, int64(d.u())
}
