package main

import (
	"bytes"
	"compress/zlib"
	"encoding/binary"
	"errors"
	"io"
	"math"
	"os"
	"runtime"
	"sync"
)

// Vlastní čtečka OSM PBF bez závislostí. Bloky se rozbalují souběžně, ale předávají v původním pořadí.
type pb struct{ dec }

func (p *pb) more() bool { return p.p < len(p.b) }
func (p *pb) tag() (int, int) {
	t := p.u()
	return int(t >> 3), int(t & 7)
}
func (p *pb) bytes() []byte {
	n := int(p.u())
	b := p.b[p.p : p.p+n]
	p.p += n
	return b
}
func (p *pb) skip(w int) {
	switch w {
	case 0:
		p.u()
	case 1:
		p.p += 8
	case 2:
		p.bytes()
	case 5:
		p.p += 4
	}
}
func packed(b []byte, signed bool) []int64 {
	d := dec{b: b}
	out := make([]int64, 0, len(b))
	for d.p < len(b) {
		if signed {
			out = append(out, d.i())
		} else {
			out = append(out, int64(d.u()))
		}
	}
	return out
}

func readPBF(path string, fn func([]*Obj) error) error { return readBlocks(path, pbfBlock, fn) }
func readBlocks[T any](path string, parse func([]byte) (T, error), fn func(T) error) (err error) {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	type res struct {
		o   T
		err error
	}
	queue, stop := make(chan chan res, runtime.GOMAXPROCS(0)+2), make(chan struct{})
	var rerr error
	var once sync.Once
	defer once.Do(func() { close(stop) })
	go func() {
		defer close(queue)
		var l [4]byte
		for {
			if _, e := io.ReadFull(f, l[:]); e != nil {
				if e != io.EOF {
					rerr = e
				}
				return
			}
			h := make([]byte, binary.BigEndian.Uint32(l[:]))
			if _, rerr = io.ReadFull(f, h); rerr != nil {
				return
			}
			p, typ, size := pb{dec{b: h}}, "", 0
			for p.more() {
				switch n, w := p.tag(); n {
				case 1:
					typ = string(p.bytes())
				case 3:
					size = int(p.u())
				default:
					p.skip(w)
				}
			}
			body := make([]byte, size)
			if _, rerr = io.ReadFull(f, body); rerr != nil {
				return
			}
			if typ != "OSMData" {
				continue
			}
			c := make(chan res, 1)
			select {
			case queue <- c:
			case <-stop:
				return
			}
			go func() { o, e := parse(body); c <- res{o, e} }()
		}
	}()
	for c := range queue {
		r := <-c
		if r.err != nil {
			return r.err
		}
		if err = fn(r.o); err != nil {
			return err
		}
	}
	return rerr
}

func pbfRaw(blob []byte) (raw []byte, err error) {
	p := pb{dec{b: blob}}
	for p.more() {
		switch n, w := p.tag(); n {
		case 1:
			raw = p.bytes()
		case 3:
			z, e := zlib.NewReader(bytes.NewReader(p.bytes()))
			if e != nil {
				return nil, e
			}
			if raw, e = io.ReadAll(z); e != nil {
				return nil, e
			}
		case 2:
			p.u()
		default:
			if w == 2 {
				return nil, errors.New("nepodporovaná komprese PBF")
			}
			p.skip(w)
		}
	}
	return raw, nil
}
func pbfBlock(blob []byte) (out []*Obj, err error) {
	defer func() {
		if r := recover(); r != nil {
			err = errors.New("poškozený blok PBF")
		}
	}()
	raw, err := pbfRaw(blob)
	if err != nil {
		return nil, err
	}
	var str []string
	var groups [][]byte
	gran, latO, lonO, dateG := int64(100), int64(0), int64(0), int64(1000)
	p := pb{dec{b: raw}}
	for p.more() {
		switch n, w := p.tag(); n {
		case 1:
			s := pb{dec{b: p.bytes()}}
			for s.more() {
				s.tag()
				str = append(str, string(s.bytes()))
			}
		case 2:
			groups = append(groups, p.bytes())
		case 17:
			gran = int64(p.u())
		case 18:
			dateG = int64(p.u())
		case 19:
			latO = int64(p.u())
		case 20:
			lonO = int64(p.u())
		default:
			p.skip(w)
		}
	}
	co := func(off, v int64) int32 { return int32(math.Round(float64(off+gran*v) / 100)) }
	for _, g := range groups {
		q := pb{dec{b: g}}
		for q.more() {
			n, w := q.tag()
			switch n {
			case 2: // husté uzly
				var ids, lat, lon, kv, ver, ts, cs []int64
				d := pb{dec{b: q.bytes()}}
				for d.more() {
					switch k, w := d.tag(); k {
					case 1:
						ids = packed(d.bytes(), true)
					case 5:
						i := pb{dec{b: d.bytes()}}
						for i.more() {
							switch k, w := i.tag(); k {
							case 1:
								ver = packed(i.bytes(), false)
							case 2:
								ts = packed(i.bytes(), true)
							case 3:
								cs = packed(i.bytes(), true)
							default:
								i.skip(w)
							}
						}
					case 8:
						lat = packed(d.bytes(), true)
					case 9:
						lon = packed(d.bytes(), true)
					case 10:
						kv = packed(d.bytes(), false)
					default:
						d.skip(w)
					}
				}
				arr := make([]Obj, len(ids))
				var id, la, lo, t, c int64
				k := 0
				for i := range ids {
					id, la, lo = id+ids[i], la+lat[i], lo+lon[i]
					o := &arr[i]
					o.ID, o.Pt = id, Pt{co(latO, la), co(lonO, lo)}
					if i < len(ver) {
						o.Ver = int32(ver[i])
					}
					if i < len(ts) {
						t += ts[i]
						o.TS = t * dateG / 1000
					}
					if i < len(cs) {
						c += cs[i]
						o.CS = c
					}
					for k < len(kv) && kv[k] != 0 {
						o.Tags = append(o.Tags, Tag{str[kv[k]], str[kv[k+1]]})
						k += 2
					}
					k++
					o.fixBox()
					out = append(out, o)
				}
			case 3, 4:
				o := &Obj{T: uint8(n - 2)}
				var ks, vs, roles, ids, types []int64
				d := pb{dec{b: q.bytes()}}
				for d.more() {
					switch k, w := d.tag(); k {
					case 1:
						o.ID = int64(d.u())
					case 2:
						ks = packed(d.bytes(), false)
					case 3:
						vs = packed(d.bytes(), false)
					case 4:
						i := pb{dec{b: d.bytes()}}
						for i.more() {
							switch k, w := i.tag(); k {
							case 1:
								o.Ver = int32(i.u())
							case 2:
								o.TS = int64(i.u()) * dateG / 1000
							case 3:
								o.CS = int64(i.u())
							default:
								i.skip(w)
							}
						}
					case 8:
						if n == 3 {
							ids = packed(d.bytes(), true)
						} else {
							roles = packed(d.bytes(), false)
						}
					case 9:
						ids = packed(d.bytes(), true)
					case 10:
						types = packed(d.bytes(), false)
					default:
						d.skip(w)
					}
				}
				for i := range ks {
					o.Tags = append(o.Tags, Tag{str[ks[i]], str[vs[i]]})
				}
				var id int64
				for i := range ids {
					id += ids[i]
					if n == 3 {
						ids[i] = id
					} else {
						o.Mem = append(o.Mem, Member{uint8(types[i]), id, str[roles[i]]})
					}
				}
				if n == 3 {
					o.Refs = ids
				}
				out = append(out, o)
			default:
				q.skip(w)
			}
		}
	}
	return out, nil
}
