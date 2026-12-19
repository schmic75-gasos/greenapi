package main

import (
	"bufio"
	"bytes"
	"math"
	"slices"
	"sort"
	"strconv"
	"strings"
)

// Odvozené prvky, cykly a porovnávání dvou okamžiků v Overpass QL.
const DERIVED uint8 = 4

type Derived struct {
	Kind  string
	Lines [][]Pt
}
type geomVal [][]Pt // výsledek geom(), hull() a center() uvnitř výrazů

func (q *Query) derive(kind string, at int, src *Obj) *Obj {
	q.p = at
	q.made++
	o := &Obj{T: DERIVED, ID: q.made, D: &Derived{Kind: kind}, Box: emptyBox()}
	for {
		q.ws()
		if q.p >= len(q.src) || q.src[q.p] == ';' || strings.HasPrefix(q.src[q.p:], "->") || q.src[q.p] == ')' {
			break
		}
		switch {
		case q.try("::=::"):
			if src != nil {
				for _, t := range src.Tags {
					o.set(t.K, t.V)
				}
			}
		case q.try("!"):
			k := q.str()
			o.Tags = slices.DeleteFunc(o.Tags, func(t Tag) bool { return t.K == k })
		case q.try("::id"):
			q.need("=")
			if f, ok := toNum(q.evalTop(src)); ok {
				o.ID = int64(f)
			}
		case q.try("::geom"):
			q.need("=")
			if g, ok := q.evalTop(src).(geomVal); ok {
				o.D.Lines = g
			}
		default:
			k := q.str()
			q.need("=")
			o.set(k, toStr(q.evalTop(src)))
		}
		if !q.try(",") {
			break
		}
	}
	for _, l := range o.D.Lines {
		for _, p := range l {
			o.Box.add(p)
		}
	}
	return o
}
func (o *Obj) set(k, v string) {
	for i := range o.Tags {
		if o.Tags[i].K == k {
			o.Tags[i].V = v
			return
		}
	}
	o.Tags = append(o.Tags, Tag{k, v})
}
func (q *Query) make() (Set, string) {
	o := q.derive(q.kind(), q.p, nil)
	return Set{o.Key(): o}, q.into()
}
func (q *Query) kind() string {
	k := q.word()
	if k == "" {
		q.fail("chybí jméno nového prvku, třeba make stat pocet=count(nodes)")
	}
	return k
}
func (q *Query) convert(in string) (Set, string) {
	kind, at, res := q.kind(), q.p, Set{}
	if len(q.sets[in]) == 0 { // i bez prvků se musí přečíst zápis
		q.derive(kind, at, nil)
		return res, q.into()
	}
	for _, o := range sorted(q.sets[in], false) {
		q.check()
		d := q.derive(kind, at, o)
		k := d.Key()
		for _, dup := res[k]; dup; _, dup = res[k] { // ::id se může opakovat, třeba node 5 a way 5
			k++
		}
		res[k] = d
		if len(res) > q.maxObj {
			panic(errTooBig)
		}
	}
	return res, q.into()
}

// loopFor rozdělí množinu podle hodnoty výrazu a pro každou skupinu provede blok.
func (q *Query) loopFor() {
	in := q.name()
	into := q.into()
	q.need("(")
	at := q.p
	q.skipExpr()
	q.need(")")
	start, groups := q.p, map[string]Set{}
	for k, o := range q.sets[in] {
		q.p = at
		v := toStr(q.evalTop(o))
		if groups[v] == nil {
			groups[v] = Set{}
		}
		groups[v][k] = o
	}
	q.p = start
	if len(groups) == 0 {
		q.skipBlock()
		return
	}
	keys := make([]string, 0, len(groups))
	for k := range groups {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		q.check()
		q.p = start
		q.sets[into], q.vals[into] = groups[k], k
		q.block()
	}
}

// complete opakuje blok, dokud přibývají nové prvky.
func (q *Query) complete() {
	limit := 4096
	in := q.name()
	if q.try("(") {
		limit = int(q.int())
		q.need(")")
	}
	into := q.into()
	start, acc := q.p, Set{}
	for k, o := range q.sets[in] {
		acc[k] = o
	}
	for i := 0; ; i++ {
		q.check()
		cur := Set{}
		for k, o := range acc {
			cur[k] = o
		}
		q.p = start
		q.sets[into] = cur
		q.block()
		n := len(acc)
		for k, o := range q.sets[into] {
			acc[k] = o
		}
		if len(acc) > q.maxObj {
			panic(errTooBig)
		}
		if len(acc) == n || i+1 >= limit {
			break
		}
	}
	q.sets[into] = acc
}

// compare nechá jen prvky, které se mezi oběma okamžiky [diff:] nebo [adiff:] liší.
func (q *Query) compare(in string) (Set, string) {
	if q.diff == nil {
		q.fail("compare potřebuje nastavení [diff:\"od\",\"do\"] nebo [adiff:\"od\",\"do\"]")
	}
	at := -1
	if q.try("(") {
		if q.word() != "delta" {
			q.fail("compare zná jen delta, třeba compare(delta:t[\"name\"])")
		}
		q.need(":")
		at = q.p
		q.skipExpr()
		q.need(")")
	}
	end, res := q.p, Set{}
	for k, o := range q.sets[in] {
		if o.T > REL {
			continue
		}
		a, b := q.version(q.diff.past[0], o), q.version(q.diff.past[1], o)
		differ := false
		if at < 0 {
			differ = (a == nil) != (b == nil) || a != nil && (a.Ver != b.Ver || a.Box != b.Box || !slices.Equal(a.Pts, b.Pts) || !slices.Equal(a.Tags, b.Tags))
		} else {
			val := func(x *Obj) string {
				if x == nil {
					return "\x00"
				}
				q.p = at
				return toStr(q.evalTop(x))
			}
			differ = val(a) != val(b)
		}
		if differ {
			res[k] = o
		}
	}
	q.p = end
	if q.try("(") { // volitelný blok příkazů jen nad rozdílnými prvky
		keep := q.sets["_"]
		q.sets["_"] = res
		for !q.try(")") {
			if q.p >= len(q.src) {
				q.fail("chybí „)“")
			}
			q.statement()
		}
		q.sets["_"] = keep
	}
	return res, q.into()
}
func (q *Query) version(past map[uint64]*Obj, o *Obj) *Obj {
	if x, ok := past[o.Key()]; ok {
		return x
	}
	if o.T == NODE {
		return q.s.Node(o.ID, q.nc)
	}
	return q.s.Get(o.T, o.ID)
}

type diffRun struct {
	past [2]map[uint64]*Obj
	aug  bool
}
type capture struct {
	format string
	aug    bool
	order  []uint64
	m      map[uint64][2][]byte // [otisk pro porovnání, text pro výstup]
}

func (c *capture) Count([4]int) {}
func (c *capture) Obj(o *Obj, m OutMode, q *Query) {
	sig := m
	sig.Meta, sig.Geom = true, c.aug
	if o.T > REL { // odvozené prvky se párují podle pořadí
		sig.Meta = false
	}
	s, out := objJSON(nil, o, sig, q.member), []byte{}
	if c.format == "xml" {
		var b bytes.Buffer
		w := bufio.NewWriter(&b)
		(&xmlWriter{w}).Obj(o, m, q)
		w.Flush()
		out = b.Bytes()
	} else if c.format == "geojson" {
		out = feature(nil, o, true, q.member)
	} else {
		out = objJSON(nil, o, m, q.member)
	}
	k := o.Key()
	if _, ok := c.m[k]; !ok {
		c.order = append(c.order, k)
	}
	c.m[k] = [2][]byte{s, out}
}

// runDiff pustí tělo dotazu nad oběma stavy mapy a vypíše rozdíl.
func (q *Query) runDiff(body func(), raw func(action string, old, now []byte)) {
	src, at := q.src, q.p
	var c [2]*capture
	for i := range c {
		c[i] = &capture{format: q.format, aug: q.diff.aug, m: map[uint64][2][]byte{}}
		q.src, q.p, q.sets, q.vals, q.made = src, at, map[string]Set{"_": {}}, map[string]string{}, 0
		q.past, q.out = q.diff.past[i], c[i]
		body()
	}
	for _, k := range c[0].order {
		a := c[0].m[k]
		if b, ok := c[1].m[k]; !ok {
			raw("delete", a[1], nil)
		} else if !bytes.Equal(a[0], b[0]) {
			raw("modify", a[1], b[1])
		}
	}
	for _, k := range c[1].order {
		if _, ok := c[0].m[k]; !ok {
			raw("create", nil, c[1].m[k][1])
		}
	}
}
func diffText(format, action string, old, now []byte) []byte {
	var b []byte
	switch format {
	case "xml":
		b = append(b, `<action type="`+action+"\">\n"...)
		if action == "create" {
			b = append(b, now...)
		} else {
			b = append(append(append(b, "<old>\n"...), old...), "</old>\n"...)
			if now != nil {
				b = append(append(append(b, "<new>\n"...), now...), "</new>\n"...)
			}
		}
		return append(b, "</action>\n"...)
	case "geojson": // platný GeoJSON: novější podoba s popisem změny
		f := now
		if f == nil {
			f = old
		}
		b = append(b, f[:len(f)-1]...)
		b = append(b, `,"action":"`+action+`"`...)
		if action == "modify" {
			b = append(append(b, `,"old":`...), old...)
		}
		return append(b, '}')
	}
	b = append(b, `{"type":"action","action":"`+action+`"`...)
	if old != nil {
		b = append(append(b, `,"old":`...), old...)
	}
	if now != nil {
		b = append(append(b, `,"new":`...), now...)
	}
	return append(b, '}')
}

// aggregate: funkce přes celou množinu. Druhá návratová hodnota říká, zda šlo o takovou funkci.
func (q *Query) aggregate(set, w string) (any, bool) {
	if !slices.Contains([]string{"u", "min", "max", "sum", "avg", "set", "gcat"}, w) {
		return nil, false
	}
	at := q.p
	q.skipExpr()
	end := q.p
	var vals []string
	for _, o := range sorted(q.sets[set], false) {
		q.p = at
		vals = append(vals, toStr(q.evalTop(o)))
	}
	q.p = end
	q.need(")")
	switch w {
	case "u":
		out := ""
		for _, v := range vals {
			if v == "" || v == out {
				continue
			}
			if out != "" {
				return "< multiple values found >", true
			}
			out = v
		}
		return out, true
	case "set", "gcat":
		l := slices.DeleteFunc(vals, func(v string) bool { return v == "" })
		if w == "set" {
			slices.Sort(l)
			l = slices.Compact(l)
		}
		return strings.Join(l, ";"), true
	}
	best, sum, n := math.NaN(), 0.0, 0
	text := ""
	for _, v := range vals {
		f, ok := toNum(v)
		if !ok {
			if v != "" && (text == "" || w == "min" && v < text || w == "max" && v > text) {
				text = v
			}
			continue
		}
		n++
		sum += f
		if n == 1 || w == "min" && f < best || w == "max" && f > best {
			best = f
		}
	}
	switch {
	case w == "sum":
		return sum, true
	case n == 0:
		return text, true
	case w == "avg":
		return sum / float64(n), true
	}
	return best, true
}

// hull je konvexní obal bodů.
func hull(g [][]Pt) geomVal {
	var p []Pt
	for _, l := range g {
		for _, q := range l {
			if q.Lat != noCoord {
				p = append(p, q)
			}
		}
	}
	slices.SortFunc(p, func(a, b Pt) int {
		if a.Lon != b.Lon {
			return int(a.Lon) - int(b.Lon)
		}
		return int(a.Lat) - int(b.Lat)
	})
	p = slices.Compact(p)
	if len(p) < 3 {
		return geomVal{p}
	}
	half := func(it func(func(Pt) bool)) (h []Pt) {
		for q := range it {
			for len(h) > 1 && (float64(h[len(h)-1].Lon)-float64(h[len(h)-2].Lon))*(float64(q.Lat)-float64(h[len(h)-2].Lat))-(float64(h[len(h)-1].Lat)-float64(h[len(h)-2].Lat))*(float64(q.Lon)-float64(h[len(h)-2].Lon)) <= 0 {
				h = h[:len(h)-1]
			}
			h = append(h, q)
		}
		return
	}
	a := half(func(y func(Pt) bool) {
		for _, q := range p {
			if !y(q) {
				return
			}
		}
	})
	b := half(func(y func(Pt) bool) {
		for i := len(p) - 1; i >= 0; i-- {
			if !y(p[i]) {
				return
			}
		}
	})
	return geomVal{append(a, b[1:]...)}
}

// ---- Výstup odvozených prvků
func (d *Derived) geometry(b []byte) []byte {
	var ls [][]Pt
	for _, l := range d.Lines {
		if len(l) > 0 {
			ls = append(ls, l)
		}
	}
	switch {
	case len(ls) == 0:
		return append(b, "null"...)
	case len(ls) == 1 && len(ls[0]) == 1:
		b = append(b, `{"type":"Point","coordinates":[`...)
		b = append(jco(b, ls[0][0].Lon), ',')
		return append(jco(b, ls[0][0].Lat), "]}"...)
	case len(ls) == 1 && len(ls[0]) > 3 && ls[0][0] == ls[0][len(ls[0])-1]:
		b = append(b, `{"type":"Polygon","coordinates":[`...)
		return append(jline(b, ls[0]), "]}"...)
	}
	b = append(b, `{"type":"MultiLineString","coordinates":[`...)
	n := 0
	for _, l := range ls {
		if len(l) < 2 {
			continue
		}
		if n++; n > 1 {
			b = append(b, ',')
		}
		b = jline(b, l)
	}
	return append(b, "]}"...)
}
func derivedJSON(b []byte, o *Obj, m OutMode) []byte {
	b = append(b, `{"type":`...)
	b = jstr(b, o.D.Kind)
	b = append(append(b, `,"id":`...), strconv.FormatInt(o.ID, 10)...)
	if m.Geom || m.Center || m.BB {
		b = o.D.geometry(append(b, `,"geometry":`...))
	}
	if m.Tags {
		b = jtags(append(b, `,"tags":`...), o.Tags)
	}
	return append(b, '}')
}
func derivedFeature(b []byte, o *Obj) []byte {
	b = append(b, `{"type":"Feature","id":`...)
	b = jstr(b, o.D.Kind+"/"+itoa(o.ID))
	b = o.D.geometry(append(b, `,"geometry":`...))
	return append(jtags(append(b, `,"properties":`...), o.Tags), '}')
}
