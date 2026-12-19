package main

import (
	"bufio"
	"encoding/xml"
	"math"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"
)

// ---- Rychlý zápis JSON bez reflexe
func jstr(b []byte, s string) []byte {
	b = append(b, '"')
	for i := 0; i < len(s); {
		c := s[i]
		switch {
		case c == '"' || c == '\\':
			b = append(b, '\\', c)
		case c == '\n':
			b = append(b, '\\', 'n')
		case c < 32 || c == '<' || c == 127:
			b = append(b, '\\', 'u', '0', '0', "0123456789abcdef"[c>>4], "0123456789abcdef"[c&15])
		case c >= 128:
			r, n := utf8.DecodeRuneInString(s[i:])
			b = utf8.AppendRune(b, r)
			i += n
			continue
		default:
			b = append(b, c)
		}
		i++
	}
	return append(b, '"')
}
func jco(b []byte, v int32) []byte {
	n := int64(v)
	if n < 0 {
		b, n = append(b, '-'), -n
	}
	b = strconv.AppendInt(b, n/1e7, 10)
	f := n % 1e7
	if f == 0 {
		return b
	}
	b = append(b, '.')
	for d := int64(1e6); f > 0; d /= 10 {
		b = append(b, byte('0'+f/d))
		f %= d
	}
	return b
}
func jlatlon(b []byte, p Pt) []byte {
	if p.Lat == noCoord {
		return append(b, "null"...)
	}
	b = append(b, `{"lat":`...)
	b = jco(b, p.Lat)
	b = append(b, `,"lon":`...)
	return append(jco(b, p.Lon), '}')
}
func jtags(b []byte, t []Tag) []byte {
	b = append(b, '{')
	for i, x := range t {
		if i > 0 {
			b = append(b, ',')
		}
		b = append(jstr(b, x.K), ':')
		b = jstr(b, x.V)
	}
	return append(b, '}')
}
func jbox(b []byte, x Box) []byte {
	b = append(b, `{"minlat":`...)
	b = append(jco(b, x.S), `,"minlon":`...)
	b = append(jco(b, x.W), `,"maxlat":`...)
	b = append(jco(b, x.N), `,"maxlon":`...)
	return append(jco(b, x.E), '}')
}

func objJSON(b []byte, o *Obj, m OutMode, member func(Member) *Obj) []byte {
	if o.T > REL {
		return derivedJSON(b, o, m)
	}
	b = append(b, `{"type":"`...)
	b = append(b, typeName[o.T]...)
	b = append(b, `","id":`...)
	b = strconv.AppendInt(b, o.ID, 10)
	if m.Meta && o.Ver > 0 {
		b = append(b, `,"timestamp":"`...)
		b = append(b, iso(o.TS)...)
		b = append(b, `","version":`...)
		b = strconv.AppendInt(b, int64(o.Ver), 10)
		b = append(b, `,"changeset":`...)
		b = strconv.AppendInt(b, o.CS, 10)
		if n, id := authorOf(o.CS); n != "" {
			b = jstr(append(b, `,"user":`...), n)
			if id > 0 {
				b = strconv.AppendInt(append(b, `,"uid":`...), id, 10)
			}
		}
	}
	if o.T == NODE && (m.Full || m.Geom || m.Center || m.BB) {
		b = append(b, `,"lat":`...)
		b = append(jco(b, o.Pt.Lat), `,"lon":`...)
		b = jco(b, o.Pt.Lon)
	}
	if o.T != NODE && !o.Box.empty() {
		if m.Center {
			b = append(b, `,"center":`...)
			b = jlatlon(b, o.Box.center())
		}
		if m.BB || m.Geom {
			b = append(b, `,"bounds":`...)
			b = jbox(b, o.Box)
		}
	}
	if o.T == WAY {
		if m.Refs {
			b = append(b, `,"nodes":[`...)
			for i, r := range o.Refs {
				if i > 0 {
					b = append(b, ',')
				}
				b = strconv.AppendInt(b, r, 10)
			}
			b = append(b, ']')
		}
		if m.Geom {
			b = append(b, `,"geometry":[`...)
			for i, p := range o.Pts {
				if i > 0 {
					b = append(b, ',')
				}
				b = jlatlon(b, p)
			}
			b = append(b, ']')
		}
	}
	if o.T == REL && m.Refs {
		b = append(b, `,"members":[`...)
		for i, x := range o.Mem {
			if i > 0 {
				b = append(b, ',')
			}
			b = append(b, `{"type":"`...)
			b = append(b, typeName[x.T]...)
			b = append(b, `","ref":`...)
			b = strconv.AppendInt(b, x.ID, 10)
			b = append(b, `,"role":`...)
			b = jstr(b, x.Role)
			if m.Geom && x.T != REL {
				if y := member(x); y != nil {
					if x.T == NODE {
						b = append(b, `,"lat":`...)
						b = append(jco(b, y.Pt.Lat), `,"lon":`...)
						b = jco(b, y.Pt.Lon)
					} else {
						b = append(b, `,"geometry":[`...)
						for i, p := range y.Pts {
							if i > 0 {
								b = append(b, ',')
							}
							b = jlatlon(b, p)
						}
						b = append(b, ']')
					}
				}
			}
			b = append(b, '}')
		}
		b = append(b, ']')
	}
	if m.Tags && len(o.Tags) > 0 {
		b = append(b, `,"tags":`...)
		b = jtags(b, o.Tags)
	}
	return append(b, '}')
}

type jsonWriter struct {
	w *bufio.Writer
	b []byte
	n int
}

func (j *jsonWriter) sep() {
	if j.n > 0 {
		j.w.WriteString(",\n")
	}
	j.n++
}
func (j *jsonWriter) Obj(o *Obj, m OutMode, q *Query) {
	j.sep()
	j.b = objJSON(j.b[:0], o, m, q.member)
	j.w.Write(j.b)
}
func (j *jsonWriter) Count(n [4]int) {
	j.sep()
	j.w.WriteString(`{"type":"count","id":0,"tags":{"nodes":"` + strconv.Itoa(n[1]) + `","ways":"` + strconv.Itoa(n[2]) + `","relations":"` + strconv.Itoa(n[3]) + `","total":"` + strconv.Itoa(n[0]) + `"}}`)
}

// ---- GeoJSON
func jline(b []byte, l []Pt) []byte {
	b = append(b, '[')
	first := true
	for _, p := range l {
		if p.Lat == noCoord {
			continue
		}
		if !first {
			b = append(b, ',')
		}
		first = false
		b = append(b, '[')
		b = append(jco(b, p.Lon), ',')
		b = append(jco(b, p.Lat), ']')
	}
	return append(b, ']')
}

var areaKeys = []string{"building", "landuse", "natural", "leisure", "amenity", "shop", "tourism", "place", "boundary", "aeroway", "historic", "office", "building:part", "area:highway", "water"}

func isPolygon(o *Obj) bool {
	if !isArea(o) || o.Get("area") == "no" {
		return false
	}
	if o.T == REL || o.Get("area") == "yes" {
		return true
	}
	return o.Get("highway") == "" && o.Get("barrier") == "" && slices.ContainsFunc(areaKeys, o.matchKey)
}
func geoJSON(b []byte, o *Obj, member func(Member) *Obj) []byte {
	if o.T == NODE {
		b = append(b, `{"type":"Point","coordinates":[`...)
		b = append(jco(b, o.Pt.Lon), ',')
		return append(jco(b, o.Pt.Lat), "]}"...)
	}
	if o.T == WAY {
		if isPolygon(o) {
			b = append(b, `{"type":"Polygon","coordinates":[`...)
			return append(jline(b, o.Pts), "]}"...)
		}
		b = append(b, `{"type":"LineString","coordinates":`...)
		return append(jline(b, o.Pts), '}')
	}
	var outer, inner, lines [][]Pt
	for _, m := range o.Mem {
		if x := member(m); x != nil && x.T == WAY && m.Role != "subarea" {
			lines = append(lines, x.Pts)
			if m.Role == "inner" {
				inner = append(inner, x.Pts)
			} else {
				outer = append(outer, x.Pts)
			}
		}
	}
	if isPolygon(o) && len(outer) > 0 {
		out, ok := rings(outer), true
		for _, r := range out {
			ok = ok && len(r) > 3 && r[0] == r[len(r)-1]
		}
		if ok {
			in := rings(inner)
			b = append(b, `{"type":"MultiPolygon","coordinates":[`...)
			for i, r := range out {
				if i > 0 {
					b = append(b, ',')
				}
				if ringArea(r) < 0 {
					slices.Reverse(r)
				}
				b = jline(append(b, '['), r)
				p := newPoly([][]Pt{r})
				for _, h := range in {
					if len(h) > 3 && p != nil && p.has(lerp(h[0], h[1], .5)) {
						if ringArea(h) > 0 {
							slices.Reverse(h)
						}
						b = jline(append(b, ','), h)
					}
				}
				b = append(b, ']')
			}
			return append(b, "]}"...)
		}
	}
	b = append(b, `{"type":"MultiLineString","coordinates":[`...)
	for i, l := range lines {
		if i > 0 {
			b = append(b, ',')
		}
		b = jline(b, l)
	}
	return append(b, "]}"...)
}
func feature(b []byte, o *Obj, meta bool, member func(Member) *Obj) []byte {
	if o.T > REL {
		return derivedFeature(b, o)
	}
	b = append(b, `{"type":"Feature","id":"`...)
	b = append(b, typeName[o.T]+"/"+itoa(o.ID)...)
	b = append(b, `","geometry":`...)
	b = geoJSON(b, o, member)
	b = append(b, `,"properties":`...)
	b = jtags(b, o.Tags)
	if meta {
		b = append(b, `,"meta":{"version":`+itoa(int64(o.Ver))+`,"timestamp":"`+iso(o.TS)+`","changeset":`+itoa(o.CS)...)
		if n, _ := authorOf(o.CS); n != "" {
			b = jstr(append(b, `,"user":`...), n)
		}
		b = append(b, '}')
	}
	return append(b, '}')
}

type geoWriter struct{ jsonWriter }

func (g *geoWriter) Obj(o *Obj, m OutMode, q *Query) {
	if o.T == NODE && len(o.Tags) == 0 && !m.Tags { // pomocné uzly z „>; out skel“
		return
	}
	g.sep()
	g.b = feature(g.b[:0], o, m.Meta, q.member)
	g.w.Write(g.b)
}
func (g *geoWriter) Count(n [4]int) {}

// ---- CSV a XML
type csvWriter struct {
	w *bufio.Writer
	q *Query
}

func (c *csvWriter) Obj(o *Obj, m OutMode, q *Query) {
	p := o.Box.center()
	for i, k := range q.csv {
		if i > 0 {
			c.w.WriteString(q.csvSep)
		}
		v := ""
		switch k {
		case "::id":
			v = itoa(o.ID)
		case "::type":
			v = o.kind()

		case "::lat":
			v = string(jco(nil, p.Lat))
		case "::lon":
			v = string(jco(nil, p.Lon))
		case "::version":
			v = itoa(int64(o.Ver))
		case "::timestamp":
			v = iso(o.TS)
		case "::changeset":
			v = itoa(o.CS)
		case "::user":
			v, _ = authorOf(o.CS)
		case "::uid":
			if _, id := authorOf(o.CS); id > 0 {
				v = itoa(id)
			}
		default:
			v = o.Get(k)
		}
		if strings.ContainsAny(v, "\"\n\r"+q.csvSep) {
			v = `"` + strings.ReplaceAll(v, `"`, `""`) + `"`
		}
		c.w.WriteString(v)
	}
	c.w.WriteByte('\n')
}
func (c *csvWriter) Count(n [4]int) {
	if slices.Contains(c.q.csv, "::count") {
		c.w.WriteString(strconv.Itoa(n[0]) + "\n")
	}
}

type xmlWriter struct{ w *bufio.Writer }

func esc(s string) string {
	var b strings.Builder
	xml.EscapeText(&b, []byte(s))
	return b.String()
}
func (x *xmlWriter) Obj(o *Obj, m OutMode, q *Query) {
	w, n := x.w, o.kind()
	w.WriteString("  <" + n + ` id="` + itoa(o.ID) + `"`)
	if m.Meta && o.Ver > 0 {
		w.WriteString(` version="` + itoa(int64(o.Ver)) + `" timestamp="` + iso(o.TS) + `" changeset="` + itoa(o.CS) + `"`)
		if n, id := authorOf(o.CS); n != "" {
			w.WriteString(` user="` + esc(n) + `" uid="` + itoa(id) + `"`)
		}
	}
	if o.T == NODE {
		w.WriteString(` lat="` + string(jco(nil, o.Pt.Lat)) + `" lon="` + string(jco(nil, o.Pt.Lon)) + `"`)
	}
	w.WriteString(">\n")
	if o.T != NODE && m.Center && !o.Box.empty() {
		c := o.Box.center()
		w.WriteString(`    <center lat="` + string(jco(nil, c.Lat)) + `" lon="` + string(jco(nil, c.Lon)) + "\"/>\n")
	}
	if m.Refs {
		for i, r := range o.Refs {
			w.WriteString(`    <nd ref="` + itoa(r) + `"`)
			if p := o.Pts[i]; m.Geom && p.Lat != noCoord {
				w.WriteString(` lat="` + string(jco(nil, p.Lat)) + `" lon="` + string(jco(nil, p.Lon)) + `"`)
			}
			w.WriteString("/>\n")
		}
		for _, r := range o.Mem {
			w.WriteString(`    <member type="` + typeName[r.T] + `" ref="` + itoa(r.ID) + `" role="` + esc(r.Role) + "\"/>\n")
		}
	}
	if m.Tags {
		for _, t := range o.Tags {
			w.WriteString(`    <tag k="` + esc(t.K) + `" v="` + esc(t.V) + "\"/>\n")
		}
	}
	w.WriteString("  </" + n + ">\n")
}
func (x *xmlWriter) Count(n [4]int) {
	x.w.WriteString(`  <count total="` + strconv.Itoa(n[0]) + `" nodes="` + strconv.Itoa(n[1]) + `" ways="` + strconv.Itoa(n[2]) + `" relations="` + strconv.Itoa(n[3]) + "\"/>\n")
}

func round(f float64, d int) float64 {
	p := math.Pow(10, float64(d))
	return math.Round(f*p) / p
}
