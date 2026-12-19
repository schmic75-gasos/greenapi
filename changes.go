package main

import (
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strings"
	"time"
)

// Veřejná adresa pro odkazy v RSS. Z hlavičky Host se nebere, tu si může klient vymyslet a odpověď se ukládá.
var publicURL = env("PUBLIC_URL", "https://green.zdvac.cz")

type changeItem struct {
	Time   string                `json:"time"`
	Action string                `json:"action"`
	Type   string                `json:"type"`
	ID     int64                 `json:"id"`
	Lat    float64               `json:"lat"`
	Lon    float64               `json:"lon"`
	Tags   map[string][2]*string `json:"tags_changed,omitempty"`
	Name   string                `json:"name,omitempty"`
	Kind   string                `json:"kind,omitempty"`
	Old    json.RawMessage       `json:"old,omitempty"`
	New    json.RawMessage       `json:"new,omitempty"`
	CS     int64                 `json:"changeset,omitempty"`
	User   string                `json:"user,omitempty"`
	Ver    int32                 `json:"version,omitempty"`
}

func kindOf(o *Obj) string {
	for _, k := range kindKeys {
		if v := o.Get(k); v != "" {
			return k + "=" + v
		}
	}
	return ""
}

// window přečte společné parametry: oblast (bbox nebo název území) a časové rozmezí.
func (sv *Server) window(p Params) (box *Box, poly *Poly, name string, from, to int64, err error) {
	if box, err = p.box(); err != nil {
		return
	}
	if p.Get("area") != "" {
		var st *Stats
		var i uint32
		if st, err = sv.st(); err != nil {
			return
		}
		if i, err = st.findArea(p, "area"); err != nil {
			return
		}
		if a := st.list[i]; a != nil {
			box, poly, name = &a.P.Box, a.P, a.Name
		}
	}
	from, to = sv.s.time-86400, int64(math.MaxInt64)
	for k, v := range map[string]*int64{"from": &from, "to": &to} {
		if p.Get(k) != "" {
			t, ok := parseTime(p.Get(k))
			if !ok {
				err = bad("%s je čas, třeba 2026-12-18T10:00:00Z nebo 24h", k)
				return
			}
			*v = t
		}
	}
	return
}

// collect projde záznam změn. newest = místo prvních výsledků nechá poslední.
func (sv *Server) collect(p Params, newest bool, def float64) (out []changeItem, more bool, name string, err error) {
	box, poly, name, from, to, err := sv.window(p)
	if err != nil {
		return
	}
	fs, e := parseTags(p.Get("tags"))
	if e != nil {
		return nil, false, "", bad("%v", e)
	}
	for _, f := range fs {
		if err = f.compile(sv.s.seg); err != nil {
			return
		}
	}
	lim, err := p.num("limit", def, 1, 2000)
	if err != nil {
		return
	}
	typ, who, full := p.Get("type"), p.Get("user"), p.Get("geometry") == "true"
	if typ != "" && !slices.Contains(typeName[:], typ) {
		return nil, false, "", bad("type je node, way nebo relation")
	}
	act := p.Get("action")
	dl, n := time.Now().Add(10*time.Second), 0
	var e2 error
	sv.s.hist.each(sv.s.hist.after(from), func(e HEntry) bool {
		if e.Time > to {
			return false
		}
		if e.Act == 255 {
			return true
		}
		if n++; n&1023 == 0 && time.Now().After(dl) {
			e2 = errTimeout
			return false
		}
		t := typeName[e.Key>>62]
		if box != nil && !box.hit(e.Box) || poly != nil && !poly.has(e.Box.center()) || typ != "" && typ != t || act != "" && act != actName[e.Act] {
			return true
		}
		if who != "" && e.Act > 2 { // u smazání a posunu je v datech jen autor předchozí verze
			return true
		}
		a, b, err := sv.s.hist.load(e)
		if err != nil {
			e2 = err
			return false
		}
		c := b
		if c == nil {
			c = a
		}
		if len(c.Tags) == 0 && (a == nil || len(a.Tags) == 0) && p.Get("untagged") != "true" {
			return true
		}
		if len(fs) > 0 && !(matchAll(fs, c) || a != nil && matchAll(fs, a)) || who != "" && sv.s.user(c.CS) != who {
			return true
		}
		if len(out) >= int(lim) {
			more = true
			if !newest {
				return false
			}
			out = out[1:]
		}
		q := c.Box.center()
		x := changeItem{Time: iso(e.Time), Action: actName[e.Act], Type: t, ID: c.ID, Lat: float64(q.Lat) / 1e7, Lon: float64(q.Lon) / 1e7, Tags: tagDiff(a, b), Name: c.Get("name"), Kind: kindOf(c), CS: c.CS, Ver: c.Ver}
		if e.Act < 3 {
			x.User = sv.s.user(c.CS)
		}
		if full {
			x.Old, x.New = objOut(a), objOut(b)
		}
		out = append(out, x)
		return true
	})
	return out, more, name, e2
}
func (sv *Server) changes(p Params, r *http.Request) (any, error) {
	newest := p.Get("order") == "desc"
	out, more, _, err := sv.collect(p, newest, 200)
	if err != nil {
		return nil, err
	}
	if out == nil {
		out = []changeItem{}
	}
	if newest {
		slices.Reverse(out)
	}
	return map[string]any{"changes": out, "more": more, "available_from": iso(sv.s.seg0()), "data_time": iso(sv.s.time), "attribution": attribution}, nil
}

// changePoints je úsporná podoba pro přehrávání: [sekundy od začátku, šířka, délka, druh změny].
func (sv *Server) changePoints(p Params, r *http.Request) (any, error) {
	box, poly, _, from, to, err := sv.window(p)
	if err != nil {
		return nil, err
	}
	from = max(from, sv.s.seg0())
	const limit = 60000
	fs, e := parseTags(p.Get("tags"))
	if e != nil {
		return nil, bad("%v", e)
	}
	for _, f := range fs {
		if err = f.compile(sv.s.seg); err != nil {
			return nil, err
		}
	}
	who, act, typ := p.Get("user"), p.Get("action"), p.Get("type")
	pts, skipped, dl, n := [][4]float64{}, 0, time.Now().Add(12*time.Second), 0
	var e2 error
	sv.s.hist.each(sv.s.hist.after(from), func(e HEntry) bool {
		if e.Time > to {
			return false
		}
		if e.Act == 255 || e.Box.empty() || box != nil && !box.hit(e.Box) {
			return true
		}
		c := e.Box.center()
		if poly != nil && !poly.has(c) {
			return true
		}
		if n++; n&1023 == 0 && time.Now().After(dl) {
			e2 = errTimeout
			return false
		}
		if act != "" && act != actName[e.Act] || typ != "" && typ != typeName[e.Key>>62] || who != "" && e.Act > 2 {
			return true
		}
		t := e.Time
		if e.Act != 4 || len(fs) > 0 {
			a, b, err := sv.s.hist.load(e)
			if err != nil {
				e2 = err
				return false
			}
			if b == nil {
				b = a
			} else if b.TS > from && b.TS <= e.Time { // přesný čas úpravy místo času minutové dávky
				t = b.TS
			}
			if e.Key>>62 == uint64(NODE) && len(b.Tags) == 0 || who != "" && sv.s.user(b.CS) != who {
				return true
			}
			if len(fs) > 0 && !matchAll(fs, b) && (a == nil || !matchAll(fs, a)) {
				return true
			}
		}
		if len(pts) >= limit {
			skipped++
			return true
		}
		pts = append(pts, [4]float64{float64(t - from), round(float64(c.Lat)/1e7, 5), round(float64(c.Lon)/1e7, 5), float64(e.Act)})
		return true
	})
	if e2 != nil {
		return nil, e2
	}
	sort.SliceStable(pts, func(i, j int) bool { return pts[i][0] < pts[j][0] })
	return map[string]any{"from": iso(from), "to": iso(min(to, sv.s.time)), "points": pts, "skipped": skipped, "actions": actName, "attribution": attribution}, nil
}

// feed: odběr změn pro čtečky RSS ve formátu Atom.
func (sv *Server) feed(p Params, r *http.Request) (any, error) {
	if p.Get("bbox") == "" && p.Get("area") == "" && p.Get("tags") == "" && p.Get("user") == "" {
		return nil, bad("vyber, co sledovat: area, bbox, tags nebo user")
	}
	if p.Get("from") == "" {
		p.Set("from", "168h")
	}
	out, _, name, err := sv.collect(p, true, 100)
	if err != nil {
		return nil, err
	}
	var what []string
	for _, v := range []string{name, p.Get("tags"), p.Get("user"), p.Get("bbox")} {
		if v != "" {
			what = append(what, v)
		}
	}
	verb := map[string]string{"create": "Nové", "modify": "Upravené", "delete": "Smazané", "geometry": "Posunuté"}
	q := url.Values{}
	for k, v := range p.Values {
		if k != "from" || p.Get("from") != "168h" {
			q[k] = v
		}
	}
	self := publicURL + "/v1/feed?" + q.Encode()
	var b strings.Builder
	fmt.Fprintf(&b, "<?xml version=\"1.0\" encoding=\"UTF-8\"?>\n<feed xmlns=\"http://www.w3.org/2005/Atom\" xml:lang=\"cs\">\n<title>%s</title>\n<id>%s</id>\n<link rel=\"self\" href=\"%s\"/>\n<link href=\"%s/\"/>\n<updated>%s</updated>\n<author><name>GreenAPI</name></author>\n<rights>%s</rights>\n",
		esc("Změny v OSM: "+strings.Join(what, ", ")), esc(self), esc(self), publicURL, iso(sv.s.time), attribution)
	for i := len(out) - 1; i >= 0; i-- {
		x := out[i]
		title := x.Name
		if title == "" {
			title = x.Kind
		}
		if title == "" {
			title = fmt.Sprintf("%s/%d", x.Type, x.ID)
		}
		var d []string
		ks := make([]string, 0, len(x.Tags))
		for k := range x.Tags {
			ks = append(ks, k)
		}
		sort.Strings(ks)
		for _, k := range ks {
			v := x.Tags[k]
			switch {
			case v[0] == nil:
				d = append(d, "přidáno "+k+"="+*v[1])
			case v[1] == nil:
				d = append(d, "odebráno "+k+"="+*v[0])
			default:
				d = append(d, k+": "+*v[0]+" → "+*v[1])
			}
		}
		if len(d) == 0 {
			d = append(d, map[string]string{"create": "nový objekt", "delete": "objekt už v mapě není"}[x.Action])
			if d[0] == "" {
				d[0] = "změnila se poloha nebo členové"
			}
		}
		who := x.User
		if who == "" {
			who = "neznámý autor"
		}
		fmt.Fprintf(&b, "<entry><title>%s</title><id>tag:green.zdvac.cz,2026:%s/%d/%d/%s/%s</id><updated>%s</updated><author><name>%s</name></author><link href=\"https://www.openstreetmap.org/%s/%d\"/><content type=\"text\">%s</content></entry>\n",
			esc(verb[x.Action]+": "+title), x.Type, x.ID, x.Ver, x.Action, x.Time, x.Time, esc(who), x.Type, x.ID, esc(strings.Join(d, "\n")))
	}
	b.WriteString("</feed>\n")
	return rawBody{"application/atom+xml; charset=utf-8", []byte(b.String())}, nil
}
