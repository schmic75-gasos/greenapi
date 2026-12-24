package main

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"math"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"regexp"
	"runtime"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

//go:embed web
var web embed.FS

const attribution = "© přispěvatelé OpenStreetMap, ODbL 1.0"

type Server struct {
	s        *Store
	slots    chan struct{}
	limits   sync.Map
	perMin   float64
	cacheMu  sync.Mutex
	cache    map[string]cached
	cacheN   int
	cacheGen int64
	served   atomic.Int64
	up       sync.Map
	upSlots  chan struct{}
	memo     memo
	keys     *keyRing
	root     http.Handler // celé API, volá ho i MCP
	asks     askCache
	heavy    chan struct{} // dlouhé dotazy Overpass

	started time.Time
}
type cached struct {
	body []byte
	typ  string
}
type bucket struct {
	mu sync.Mutex
	n  float64
	t  time.Time
}

func clientIP(r *http.Request) string {
	if v := r.Header.Get("X-Forwarded-For"); v != "" { // poslední adresu připsala naše proxy, dřívější si může klient vymyslet
		p := strings.Split(v, ",")
		return strings.TrimSpace(p[len(p)-1])
	}
	h, _, _ := net.SplitHostPort(r.RemoteAddr)
	return h
}

// Params sjednocuje parametry z adresy, formuláře i JSON těla.
type Params struct{ url.Values }

// query bere středník jako běžný znak, oddělují se jím body trasy.
func query(s string) url.Values {
	v, _ := url.ParseQuery(strings.ReplaceAll(s, ";", "%3B"))
	return v
}
func (p Params) pt(a, b string) (Pt, error) {
	la, e1 := strconv.ParseFloat(p.Get(a), 64)
	lo, e2 := strconv.ParseFloat(p.Get(b), 64)
	if e1 != nil || e2 != nil || math.Abs(la) > 90 || math.Abs(lo) > 180 || math.IsNaN(la+lo) {
		return Pt{}, badParam(a, "chybí platné %s a %s", a, b)
	}
	return mkPt(la, lo), nil
}
func (p Params) num(k string, def, lo, hi float64) (float64, error) {
	if p.Get(k) == "" {
		return def, nil
	}
	f, err := strconv.ParseFloat(p.Get(k), 64)
	if err != nil || !(f >= lo && f <= hi) {
		return 0, badParam(k, "%s má být od %g do %g", k, lo, hi)
	}
	return f, nil
}
func (p Params) pts(k string, lo, hi int) (out []Pt, err error) {
	for _, x := range strings.FieldsFunc(p.Get(k), func(r rune) bool { return r == ';' || r == '|' }) {
		a, b, ok := strings.Cut(x, ",")
		la, e1 := strconv.ParseFloat(strings.TrimSpace(a), 64)
		lo, e2 := strconv.ParseFloat(strings.TrimSpace(b), 64)
		if !ok || e1 != nil || e2 != nil || !(math.Abs(la) <= 90 && math.Abs(lo) <= 180) {
			return nil, badParam(k, "%s má tvar šířka,délka;šířka,délka", k)
		}
		out = append(out, mkPt(la, lo))
	}
	if len(out) < lo || len(out) > hi {
		return nil, badParam(k, "%s potřebuje %d až %d bodů", k, lo, hi)
	}
	return
}
func (p Params) box() (*Box, error) {
	if p.Get("bbox") == "" {
		return nil, nil
	}
	f := strings.Split(p.Get("bbox"), ",")
	var a [4]float64
	for i := range a {
		var err error
		if len(f) != 4 {
			return nil, badParam("bbox", "bbox má tvar jih,západ,sever,východ")
		}
		if a[i], err = strconv.ParseFloat(strings.TrimSpace(f[i]), 64); err != nil || math.IsNaN(a[i]) {
			return nil, badParam("bbox", "bbox má tvar jih,západ,sever,východ")
		}
	}
	s, n := mkPt(a[0], a[1]), mkPt(a[2], a[3])
	if s.Lat > n.Lat || s.Lon > n.Lon {
		return nil, badParam("bbox", "bbox má tvar jih,západ,sever,východ")
	}
	return &Box{s.Lat, s.Lon, n.Lat, n.Lon}, nil
}
func (p Params) profile() (int, error) {
	v := p.Get("profile")
	switch v {
	case "", "auto", "driving":
		return CAR, nil
	case "bicycle", "cycling":
		return BIKE, nil
	case "pedestrian", "walking":
		return FOOT, nil
	}
	if i := slices.Index(profName, v); i >= 0 {
		return i, nil
	}
	if pr := presetOf(v); pr != nil {
		return pr.Base, nil
	}
	return 0, badParam("profile", "profile je jeden z: %s", profileNames())
}
func (p Params) keep() (func(*Obj) bool, error) {
	v := p.Get("open")
	if v == "" {
		return nil, nil
	}
	t := time.Now().In(zonePrague)
	if v != "now" {
		var err error
		if t, err = time.ParseInLocation("2006-01-02T15:04", v, zonePrague); err != nil {
			return nil, badParam("open", "open je now nebo místní čas 2026-12-24T18:00")
		}
	}
	return func(o *Obj) bool { x, ok := openAt(o.Get("opening_hours"), t); return ok && x }, nil
}

// Odpovědi závislé na aktuálním čase se neukládají.
var timed = map[string]bool{"/v1/transit": true, "/v1/departures": true, "/v1/reach": true}

type handler func(p Params, r *http.Request) (any, error)
type rawBody struct {
	typ string
	b   []byte
}

// api obalí funkci: limit, fronta, zámek čtení, mezipaměť, komprese. Odpověď se skládá v paměti,
// takže pomalý klient nikdy nedrží zámek a nezdrží minutovou aktualizaci.
func (sv *Server) api(cost float64, useCache, locked bool, fn handler) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Access-Control-Allow-Origin", "*")
		h.Set("Access-Control-Allow-Headers", "Content-Type, X-Requested-With, Accept, Authorization, X-API-Key")
		h.Set("Access-Control-Expose-Headers", "Retry-After, X-RateLimit-Limit, X-RateLimit-Remaining, X-RateLimit-Cost, X-Cache, Server-Timing")
		h.Set("X-Content-Type-Options", "nosniff")
		if r.Method == "OPTIONS" {
			w.WriteHeader(204)
			return
		}
		p := Params{query(r.URL.RawQuery)}
		var given []string
		fail := func(err error) { sv.failErr(w, r, err, given) }
		if r.Method != "GET" && r.Method != "POST" && r.Method != "HEAD" {
			fail(apiErr{code: 405, msg: "použij GET nebo POST"})
			return
		}
		if r.Method == "POST" {
			b, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 1<<20))
			if err != nil {
				fail(apiErr{code: 413, msg: "dotaz je větší než 1 MB"})
				return
			}
			ct := r.Header.Get("Content-Type")
			var m map[string]any
			if strings.Contains(ct, "json") && json.Unmarshal(b, &m) == nil {
				for k, v := range m {
					p.Set(k, fmt.Sprint(v))
				}
			} else if f, err := url.ParseQuery(strings.ReplaceAll(string(b), ";", "%3B")); err == nil && f.Get("data") != "" {
				for k := range f {
					p.Set(k, f.Get(k))
				}
			} else {
				p.Set("data", string(b))
			}
		}
		// Klíč: s ním platí jeho vlastní limit, bez něj limit na adresu IP.
		id, per, keyName := clientIP(r), sv.perMin, ""
		if k := requestKey(r, p); k != "" && sv.keys != nil {
			ak := sv.keys.lookup(k)
			if ak == nil || ak.Disabled {
				fail(apiErr{code: 401, msg: errUnauthorized.Error(), kind: "unauthorized"})
				return
			}
			id, per, keyName = "key:"+ak.Name, ak.PerMin, ak.Name
		}
		p.Del("key")
		p.Del("api_key")
		applyAliases(r.URL.Path, p)
		for k := range p.Values {
			given = append(given, k)
		}
		ok, left, wait := sv.take(id, per, cost)
		if per > 0 {
			h.Set("X-RateLimit-Limit", strconv.FormatFloat(per, 'f', -1, 64))
			h.Set("X-RateLimit-Remaining", strconv.Itoa(int(max(0, left))))
			h.Set("X-RateLimit-Cost", strconv.FormatFloat(cost, 'f', -1, 64))
		}
		if keyName != "" {
			sv.keys.count(keyName, cost, !ok)
		}
		if !ok {
			h.Set("Retry-After", strconv.Itoa(wait))
			fail(apiErr{code: 429, msg: fmt.Sprintf("příliš mnoho dotazů, zkus to za %d s", wait)})
			return
		}
		r = r.WithContext(context.WithValue(r.Context(), keyCtx{}, keyName))
		key := ""
		if useCache && !(timed[r.URL.Path] && (p.Get("time") == "" || p.Get("time") == "now")) {
			key = r.URL.Path + "?" + p.Encode()
			if r.URL.Path == "/v1/route" && p.Get("depart") == "" && p.Get("conditional") != "false" {
				key += "|" + time.Now().In(zonePrague).Format("2006-01-02T15") + strconv.Itoa(time.Now().Minute()/15) // časová omezení: jiná čtvrthodina, jiná trasa
			}
			if c, ok := sv.cached(key); ok {
				h.Set("X-Cache", "HIT")
				sv.send(w, r, c)
				return
			}
		}
		askK, askTTL := "", time.Duration(0)
		if r.URL.Path == "/v1/ask" {
			askK, askTTL = askKey(p)
			if c, ok := sv.asks.get(askK); ok {
				h.Set("X-Cache", "HIT")
				sv.send(w, r, c)
				return
			}
		}
		select {
		case sv.slots <- struct{}{}:
			defer func() { <-sv.slots }()
		case <-time.After(5 * time.Second):
			h.Set("Retry-After", "3")
			fail(apiErr{code: 503, msg: "server je právě vytížený", kind: "busy"})
			return
		case <-r.Context().Done():
			return
		}
		t0 := time.Now()
		var out any
		var gen int64
		err := func() (err error) {
			defer func() {
				if e := recover(); e != nil {
					if e == errTooBig {
						err = errTooBig
						return
					}
					log.Printf("chyba v %s: %v\n%s", r.URL.Path, e, debug.Stack())
					err = apiErr{code: 500, msg: "vnitřní chyba serveru"}
				}
			}()
			if locked {
				sv.s.mu.RLock()
				defer sv.s.mu.RUnlock()
			}
			gen = sv.s.gen
			out, err = fn(p, r)
			return
		}()
		if err != nil {
			fail(err)
			return
		}
		c := cached{}
		if x, ok := out.(rawBody); ok {
			c.typ, c.body = x.typ, x.b
		} else {
			var b bytes.Buffer
			e := json.NewEncoder(&b)
			e.SetEscapeHTML(false)
			e.Encode(out)
			c.typ, c.body = "application/json; charset=utf-8", b.Bytes()
		}
		if len(c.body) > 900 {
			var b bytes.Buffer
			z, _ := gzip.NewWriterLevel(&b, 1)
			z.Write(c.body)
			z.Close()
			c.body = b.Bytes()
		}
		if key != "" {
			sv.keep(key, c, gen)
		}
		if askK != "" {
			sv.asks.put(askK, c, askTTL)
		}
		h.Set("Server-Timing", fmt.Sprintf("green;dur=%.2f", float64(time.Since(t0).Microseconds())/1000))
		sv.send(w, r, c)
	}
}

type keyCtx struct{}

// failErr převede chybu na stav a jednotné tělo odpovědi.
func (sv *Server) failErr(w http.ResponseWriter, r *http.Request, err error, given []string) {
	code, kind, param := 400, "", ""
	var a apiErr
	switch {
	case errors.As(err, &a):
		code, kind, param = a.code, a.kind, a.param
		if code == 503 && kind == "" && strings.Contains(a.msg, "ještě") {
			kind = "not_ready"
		}
	case err == errTimeout:
		code = 504
	case err == errTooBig:
		code = 413
	case err == errNoRoute:
		code, kind = 404, "no_route"
	case err == errNoSnap:
		code, kind = 404, "no_road"
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(code)
	e := json.NewEncoder(w)
	e.SetEscapeHTML(false)
	e.Encode(errBody(code, kind, err.Error(), param, paramsFor(r), given))
}
func (sv *Server) fail(w http.ResponseWriter, code int, msg string) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(code)
	e := json.NewEncoder(w)
	e.SetEscapeHTML(false)
	e.Encode(errBody(code, "", msg, "", nil, nil))
}
func (sv *Server) send(w http.ResponseWriter, r *http.Request, c cached) {
	sv.served.Add(1)
	b, h := c.body, w.Header()
	h.Set("Content-Type", c.typ)
	h.Set("Vary", "Accept-Encoding")
	if len(b) > 1 && b[0] == 0x1f && b[1] == 0x8b {
		if strings.Contains(r.Header.Get("Accept-Encoding"), "gzip") {
			h.Set("Content-Encoding", "gzip")
		} else if z, err := gzip.NewReader(bytes.NewReader(b)); err == nil {
			b, _ = io.ReadAll(z)
		}
	}
	h.Set("Content-Length", strconv.Itoa(len(b)))
	w.Write(b)
}

const cacheMax = 48 << 20

func (sv *Server) cached(k string) (cached, bool) {
	sv.cacheMu.Lock()
	defer sv.cacheMu.Unlock()
	c, ok := sv.cache[k]
	return c, ok && sv.cacheGen == atomic.LoadInt64(&sv.s.gen)
}
func (sv *Server) keep(k string, c cached, gen int64) {
	if len(c.body) > 4<<20 {
		return
	}
	sv.cacheMu.Lock()
	defer sv.cacheMu.Unlock()
	if gen > sv.cacheGen || sv.cache == nil || sv.cacheN > cacheMax {
		sv.cache, sv.cacheN, sv.cacheGen = map[string]cached{}, 0, gen
	}
	if gen == sv.cacheGen {
		sv.cache[k] = c
		sv.cacheN += len(c.body) + len(k) + 100
	}
}

type limitBuf struct{ bytes.Buffer }

func (l *limitBuf) Write(b []byte) (int, error) {
	if l.Len()+len(b) > 96<<20 {
		panic(errTooBig)
	}
	return l.Buffer.Write(b)
}

func (sv *Server) ql(p Params, r *http.Request) (any, error) {
	src := p.Get("data")
	if src == "" {
		src = p.Get("q")
	}
	if strings.TrimSpace(src) == "" {
		return nil, bad("pošli dotaz v parametru data")
	}
	s := sv.s
	buf := &limitBuf{}
	w := bufio.NewWriterSize(buf, 1<<16)
	// dlouhé dotazy ([timeout:N] nad výchozí limit) běží nejvýš dva naráz, ať nezahltí server
	if m := reQLTimeout.FindStringSubmatch(src); m != nil {
		if n, _ := strconv.Atoi(m[1]); n > 60 {
			select {
			case sv.heavy <- struct{}{}:
				defer func() { <-sv.heavy }()
			case <-time.After(10 * time.Second):
				return nil, apiErr{code: 503, msg: "teď už běží jiné dlouhé dotazy, zkus to za chvíli", kind: "busy"}
			}
		}
	}
	q, err := s.runQL(src, 60*time.Second, 400000, func(q *Query) (Writer, error) {
		ts := iso(s.time)
		if q.past != nil {
			ts = iso(q.pastTime)
		}
		switch q.format {
		case "geojson":
			fmt.Fprintf(w, `{"type":"FeatureCollection","attribution":"%s","timestamp":"%s","features":[`+"\n", attribution, ts)
			g := &geoWriter{jsonWriter{w: w}}
			return g, nil
		case "csv":
			if q.csvHead {
				for i, k := range q.csv {
					if i > 0 {
						w.WriteString(q.csvSep)
					}
					w.WriteString(strings.TrimPrefix(k, "::"))
				}
				w.WriteByte('\n')
			}
			return &csvWriter{w, q}, nil
		case "xml":
			fmt.Fprintf(w, "<?xml version=\"1.0\" encoding=\"UTF-8\"?>\n<osm version=\"0.6\" generator=\"GreenAPI\">\n<note>%s</note>\n<meta osm_base=\"%s\"/>\n", attribution, ts)
			return &xmlWriter{w}, nil
		}
		fmt.Fprintf(w, `{"version":0.6,"generator":"GreenAPI","osm3s":{"timestamp_osm_base":"%s","copyright":"%s"},"elements":[`+"\n", ts, attribution)
		j := &jsonWriter{w: w}
		return j, nil
	})
	if err == errTimeout && !q.timeoutSet {
		return nil, apiErr{code: 504, msg: "dotaz nestihl výchozí limit 60 s, prodluž ho na začátku dotazu, třeba [timeout:180]", kind: "timeout"}
	}
	if err != nil {
		return nil, err
	}
	typ := "application/json; charset=utf-8"
	switch q.format {
	case "csv":
		typ = "text/csv; charset=utf-8"
	case "xml":
		w.WriteString("</osm>\n")
		typ = "application/osm3s+xml; charset=utf-8"
	default:
		w.WriteString("\n]}\n")
		if q.format == "geojson" {
			typ = "application/geo+json; charset=utf-8"
		}
	}
	w.Flush()
	return rawBody{typ, buf.Bytes()}, nil
}

func (sv *Server) graphReady() error {
	if sv.s.graph == nil {
		return apiErr{code: 503, msg: "silniční síť se ještě připravuje, zkus to za chvíli"}
	}
	return nil
}
func lineString(g []Pt) json.RawMessage {
	return append(jline([]byte(`{"type":"LineString","coordinates":`), g), '}')
}
func polyline(g []Pt, prec float64) string {
	var b []byte
	var pa, po int64
	put := func(v int64) {
		u := uint64(v<<1) ^ uint64(v>>63)
		for u >= 32 {
			b = append(b, byte(u&31|32)+63)
			u >>= 5
		}
		b = append(b, byte(u)+63)
	}
	for _, p := range g {
		a, o := int64(math.Round(float64(p.Lat)/1e7*prec)), int64(math.Round(float64(p.Lon)/1e7*prec))
		put(a - pa)
		put(o - po)
		pa, po = a, o
	}
	return string(b)
}

type routeLeg struct {
	Distance float64 `json:"distance_m"`
	Duration float64 `json:"duration_s"`
	Steps    []any   `json:"steps,omitempty"`
}

func (sv *Server) routePts(pts []Pt, prof int, steps bool) ([]routeLeg, []Pt, []*Snap, error) {
	legs, geom, snaps, _, err := sv.routeFor(pts, prof, steps, nil)
	return legs, geom, snaps, err
}
func (sv *Server) snapAll(pts []Pt, prof int) (snaps []*Snap, err error) {
	if err = sv.graphReady(); err != nil {
		return
	}
	for _, q := range pts {
		x := sv.s.snap(q, prof, 5000)
		if x == nil {
			return nil, errNoSnap
		}
		snaps = append(snaps, x)
	}
	return
}
func (sv *Server) routeFor(pts []Pt, prof int, steps bool, opt *RouteOpt) (legs []routeLeg, geom []Pt, snaps []*Snap, raw []*Leg, err error) {
	if snaps, err = sv.snapAll(pts, prof); err != nil {
		return
	}
	for i := 1; i < len(snaps); i++ {
		l, e := sv.s.legFor(snaps[i-1], snaps[i], prof, opt)
		if e != nil {
			return nil, nil, nil, nil, e
		}
		rl := routeLeg{Distance: round(l.M, 1), Duration: round(l.Sec, 1)}
		if steps {
			for _, st := range l.Steps {
				rl.Steps = append(rl.Steps, map[string]any{"turn": st.Turn, "name": st.Name, "distance_m": round(st.M, 0), "duration_s": round(st.Sec, 0), "lat": float64(st.At.Lat) / 1e7, "lon": float64(st.At.Lon) / 1e7})
			}
		}
		legs, raw = append(legs, rl), append(raw, l)
		if len(geom) > 0 {
			geom = append(geom, l.Geom[1:]...)
		} else {
			geom = append(geom, l.Geom...)
		}
	}
	return
}

// order seřadí prostřední body tak, aby byla cesta co nejkratší. Začátek a konec zůstávají.
func (sv *Server) order(pts []Pt, prof int) ([]int, error) {
	snaps, err := sv.snapAll(pts, prof)
	if err != nil {
		return nil, err
	}
	n, k := sv.s.graph.net.Load(), len(pts)
	to := make([][]seed, k)
	for i, x := range snaps {
		to[i] = n.seeds(x, prof, 1)
	}
	d := make([][]float64, k)
	for i, x := range snaps {
		d[i] = make([]float64, k)
		for j, t := range n.many(prof, 0, n.seeds(x, prof, 0), to) {
			d[i][j] = float64(t)
		}
	}
	path := make([]int, 0, k) // nejbližší soused, pak vylepšování přesunem a otočením úseků
	left := map[int]bool{}
	for i := 1; i < k-1; i++ {
		left[i] = true
	}
	path = append(path, 0)
	for len(left) > 0 {
		at, best := path[len(path)-1], -1
		for i := 1; i < k-1; i++ {
			if left[i] && (best < 0 || d[at][i] < d[at][best]) {
				best = i
			}
		}
		path = append(path, best)
		delete(left, best)
	}
	path = append(path, k-1)
	total := func(p []int) (t float64) {
		for i := 1; i < len(p); i++ {
			t += d[p[i-1]][p[i]]
		}
		return
	}
	for again := true; again; {
		again = false
		for i := 1; i < k-1; i++ {
			for j := 1; j < k-1; j++ {
				if i == j {
					continue
				}
				a := slices.Clone(path)
				x := a[i]
				a = slices.Insert(slices.Delete(a, i, i+1), j, x)
				b := slices.Clone(path)
				slices.Reverse(b[min(i, j) : max(i, j)+1])
				for _, c := range [][]int{a, b} {
					if total(c) < total(path)-1 {
						path, again = c, true
					}
				}
			}
		}
	}
	return path, nil
}

type routeOut struct {
	Distance float64                       `json:"distance_m"`
	Duration float64                       `json:"duration_s"`
	Arrive   string                        `json:"arrive,omitempty"`
	Up       *float64                      `json:"climb_m,omitempty"`
	Down     *float64                      `json:"descent_m,omitempty"`
	Legs     []routeLeg                    `json:"legs"`
	Mix      map[string]map[string]float64 `json:"composition_m,omitempty"`
	Elev     [][2]float64                  `json:"elevation,omitempty"`
	Geometry any                           `json:"geometry,omitempty"`
}

func (sv *Server) route(p Params, r *http.Request) (any, error) {
	pts, err := p.pts("points", 2, 25)
	if err != nil {
		return nil, err
	}
	prof, err := p.profile()
	if err != nil {
		return nil, err
	}
	opt, err := p.routeOpts(prof)
	if err != nil {
		return nil, err
	}
	alts, err := p.num("alternatives", 1, 1, 4)
	if err != nil {
		return nil, err
	}
	gf := p.Get("geometry")
	if !slices.Contains([]string{"", "geojson", "polyline", "polyline6", "none"}, gf) {
		return nil, bad("geometry je geojson, polyline, polyline6 nebo none")
	}
	depart := time.Now().In(zonePrague)
	if v := p.Get("depart"); v != "" && v != "now" {
		if depart, err = time.ParseInLocation("2006-01-02T15:04", v, zonePrague); err != nil {
			return nil, bad("depart je místní čas 2026-12-24T18:00")
		}
	}
	if p.Get("roundtrip") == "true" {
		pts = append(pts, pts[0])
	}
	var order []int
	if p.Get("optimize") == "true" && len(pts) > 3 {
		if order, err = sv.order(pts, prof); err != nil {
			return nil, err
		}
		q := make([]Pt, len(pts))
		for i, k := range order {
			q[i] = pts[k]
		}
		pts = q
	}
	withElev := p.Get("elevation") == "true"
	if withElev && sv.s.dem == nil {
		return nil, apiErr{code: 503, msg: "výšky se ještě stahují, zkus to za pár minut"}
	}
	gpx := p.Get("format") == "gpx"
	if f := p.Get("format"); f != "" && f != "json" && !gpx {
		return nil, badParam("format", "format je json nebo gpx")
	}
	if pr := presetOf(p.Get("profile")); pr != nil && pr.Special != "" { // lodě a běžky: vlastní síť
		return sv.altRoute(p, pts, pr, depart, gf, gpx, withElev)
	}
	var lastGeom []Pt
	var lastRaw []*Leg
	build := func(o *RouteOpt) (x routeOut, ways map[int64]float64, err error) {
		legs, geom, _, raw, err := sv.routeFor(pts, prof, p.Get("steps") != "false", o)
		if err != nil {
			return
		}
		lastGeom, lastRaw = geom, raw
		x.Legs, ways = legs, map[int64]float64{}
		mix := map[string]map[string]float64{}
		for i, l := range legs {
			x.Distance, x.Duration = x.Distance+l.Distance, x.Duration+l.Duration
			for w, m := range raw[i].Ways {
				ways[w] += m
			}
			for k, v := range raw[i].Mix {
				if mix[k] == nil {
					mix[k] = map[string]float64{}
				}
				for a, m := range v {
					mix[k][a] += m
				}
			}
		}
		x.Distance, x.Duration = round(x.Distance, 1), round(x.Duration, 1)
		x.Arrive = depart.Add(time.Duration(x.Duration * float64(time.Second))).Format("2006-01-02T15:04")
		if p.Get("details") == "true" {
			for _, v := range mix {
				for a := range v {
					v[a] = round(v[a], 0)
				}
			}
			x.Mix = mix
		}
		if withElev {
			x.Elev, x.Up, x.Down = sv.s.profile(geom)
		}
		switch gf {
		case "", "geojson":
			x.Geometry = lineString(geom)
		case "polyline":
			x.Geometry = polyline(geom, 1e5)
		case "polyline6":
			x.Geometry = polyline(geom, 1e6)
		}
		return
	}
	use := opt
	if !opt.active {
		use = nil
	}
	best, ways, err := build(use)
	if err != nil {
		return nil, err
	}
	// Časová omezení (*:conditional): co na trase v době průjezdu platí, to se vyloučí a trasa se přepočítá
	var conds []condHit
	if ci := sv.s.cond.Load(); ci != nil && p.Get("conditional") != "false" {
		veh := opt.vehicle()
		for round := 0; round < 3; round++ {
			hits := ci.check(lastRaw, prof, depart, veh, opt.hgv)
			added := false
			for _, h := range hits {
				if opt.applyCond(h) {
					conds, added = append(conds, h), true
				}
			}
			if !added {
				break
			}
			opt.active = true
			x, w, err := build(opt)
			if err == errNoRoute { // zákaz odbočení: místo cílové cesty zkusit vyloučit tu, ze které se odbočuje
				for _, h := range conds {
					if h.To != 0 && opt.ways[h.To] {
						delete(opt.ways, h.To)
						opt.ways[h.Way] = true
					}
				}
				x, w, err = build(opt)
			}
			if err != nil {
				if err == errNoRoute {
					return nil, apiErr{code: 404, msg: "kvůli časovým omezením teď žádná trasa nevede (bez nich: conditional=false)", kind: "no_route"}
				}
				return nil, err
			}
			best, ways = x, w
		}
	}
	if gpx {
		return rawBody{"application/gpx+xml; charset=utf-8", sv.s.routeGPX(pts, lastGeom, profName[prof], best)}, nil
	}
	pname := profName[prof]
	if presetOf(p.Get("profile")) != nil {
		pname = p.Get("profile")
	}
	out := map[string]any{"profile": pname, "attribution": attribution, "distance_m": best.Distance, "duration_s": best.Duration, "arrive": best.Arrive, "legs": best.Legs}
	if best.Geometry != nil {
		out["geometry"] = best.Geometry
	}
	if best.Mix != nil {
		out["composition_m"] = best.Mix
	}
	if best.Elev != nil {
		out["elevation"], out["climb_m"], out["descent_m"] = best.Elev, best.Up, best.Down
	}
	if order != nil {
		out["order"] = order
	}
	if len(conds) > 0 {
		for i := range conds {
			if o := sv.s.Get(WAY, conds[i].Way); o != nil {
				conds[i].Name = wayName(o)
			}
		}
		out["conditional"] = conds
	}
	if alts > 1 { // použité cesty se postupně zdražují, až vyjde dostatečně jiná trasa
		found, used := []routeOut{}, []map[int64]float64{ways}
		o := *opt
		o.seen = map[int64]float64{}
		for try := 0; try < int(alts)+3 && len(found) < int(alts)-1; try++ {
			for w := range used[len(used)-1] {
				o.seen[w] = max(1, o.seen[w]) * 1.45
			}
			x, w, err := build(&o)
			if err != nil {
				break
			}
			used = append(used, w)
			if x.Duration > best.Duration*1.6+120 {
				break
			}
			differ := true
			for _, u := range used[:len(used)-1] {
				same := 0.0
				for k, m := range w {
					same += min(m, u[k])
				}
				differ = differ && same < .75*x.Distance
			}
			if differ {
				found = append(found, x)
			}
		}
		out["alternatives"] = found
	}
	return out, nil
}

// profile vrátí nejvýš 400 bodů [vzdálenost, výška] a celkové stoupání a klesání.
func (s *Store) profile(geom []Pt) (out [][2]float64, up, down *float64) {
	every := max(30, lineLen(geom)/400)
	dist, h := s.dem.sample(slices.Clone(geom), every)
	out = [][2]float64{}
	for i := range h {
		if !math.IsNaN(h[i]) {
			out = append(out, [2]float64{round(dist[i], 0), round(h[i], 1)})
		}
	}
	_, fine := s.dem.sample(slices.Clone(geom), 60)
	u, d := climb(fine, 3)
	u, d = round(u, 0), round(d, 0)
	return out, &u, &d
}
func (sv *Server) elevation(p Params, r *http.Request) (any, error) {
	if sv.s.dem == nil {
		return nil, apiErr{code: 503, msg: "výšky se ještě stahují, zkus to za pár minut"}
	}
	pts, err := p.pts("points", 1, 2000)
	if err != nil {
		return nil, err
	}
	hs := make([]*float64, len(pts))
	for i, q := range pts {
		if h := sv.s.dem.at(q); !math.IsNaN(h) {
			v := round(h, 1)
			hs[i] = &v
		}
	}
	out := map[string]any{"elevations_m": hs, "source": "Terrain Tiles (SRTM, EU-DEM), asi 30 m"}
	if p.Get("line") == "true" && len(pts) > 1 {
		out["profile"], out["climb_m"], out["descent_m"] = sv.s.profile(pts)
		out["distance_m"] = round(lineLen(pts), 1)
	}
	return out, nil
}

// osrm je drop-in odpověď pro aplikace napsané proti OSRM.
func (sv *Server) osrm(p Params, r *http.Request) (any, error) {
	f := strings.Split(strings.TrimPrefix(r.URL.Path, "/route/v1/"), "/")
	if len(f) != 2 {
		return nil, bad("adresa má tvar /route/v1/driving/délka,šířka;délka,šířka")
	}
	p.Set("profile", f[0])
	prof, err := p.profile()
	if err != nil {
		return nil, err
	}
	p.Set("points", f[1])
	raw := strings.Split(f[1], ";")
	for i, x := range raw {
		if a, b, ok := strings.Cut(x, ","); ok {
			raw[i] = b + "," + a
		}
	}
	p.Set("points", strings.Join(raw, ";"))
	pts, err := p.pts("points", 2, 25)
	if err != nil {
		return nil, err
	}
	legs, geom, snaps, err := sv.routePts(pts, prof, false)
	if err != nil {
		return nil, err
	}
	d, t := 0.0, 0.0
	ls, ws := []any{}, []any{}
	for _, l := range legs {
		d, t = d+l.Distance, t+l.Duration
		ls = append(ls, map[string]any{"distance": l.Distance, "duration": l.Duration, "weight": l.Duration, "summary": "", "steps": []any{}})
	}
	for _, s := range snaps {
		ws = append(ws, map[string]any{"location": []float64{float64(s.At.Lon) / 1e7, float64(s.At.Lat) / 1e7}, "distance": round(s.Dist, 1), "name": wayName(s.ways[0].o)})
	}
	rt := map[string]any{"distance": round(d, 1), "duration": round(t, 1), "weight": round(t, 1), "weight_name": "duration", "legs": ls}
	if p.Get("overview") != "false" {
		switch p.Get("geometries") {
		case "geojson":
			rt["geometry"] = lineString(geom)
		case "polyline6":
			rt["geometry"] = polyline(geom, 1e6)
		default:
			rt["geometry"] = polyline(geom, 1e5)
		}
	}
	return map[string]any{"code": "Ok", "routes": []any{rt}, "waypoints": ws}, nil
}
func (sv *Server) matrix(p Params, r *http.Request) (any, error) {
	if err := sv.graphReady(); err != nil {
		return nil, err
	}
	from, err := p.pts("from", 1, 100)
	if err != nil {
		return nil, err
	}
	to := from
	if p.Get("to") != "" {
		if to, err = p.pts("to", 1, 100); err != nil {
			return nil, err
		}
	}
	prof, err := p.profile()
	if err != nil {
		return nil, err
	}
	n := sv.s.graph.net.Load()
	seeds := func(l []Pt, dir int) ([][]seed, []*Snap) {
		out, sn := make([][]seed, len(l)), make([]*Snap, len(l))
		for i, q := range l {
			if x := sv.s.snap(q, prof, 5000); x != nil {
				out[i], sn[i] = n.seeds(x, prof, dir), x
			}
		}
		return out, sn
	}
	a, _ := seeds(from, 0)
	b, _ := seeds(to, 1)
	res := make([][]*float64, len(from))
	for i := range from {
		res[i] = make([]*float64, len(to))
		for j, t := range n.many(prof, 0, a[i], b) {
			if from[i] == to[j] {
				t = 0
			}
			if t != inf {
				v := round(float64(t)/1000, 1)
				res[i][j] = &v
			}
		}
	}
	return map[string]any{"profile": profName[prof], "durations_s": res, "attribution": attribution}, nil
}
func (sv *Server) reach(p Params, r *http.Request) (any, error) {
	if err := sv.graphReady(); err != nil {
		return nil, err
	}
	at, err := p.pt("lat", "lon")
	if err != nil {
		return nil, err
	}
	pub := p.Get("profile") == "transit"
	if pub {
		p.Set("profile", "foot")
	}
	prof, err := p.profile()
	if err != nil {
		return nil, err
	}
	ms := p.Get("minutes")
	if ms == "" {
		ms = "10"
	}
	var lim []float64
	for _, x := range strings.Split(ms, ",") {
		f, err := strconv.ParseFloat(strings.TrimSpace(x), 64)
		if err != nil || !(f > 0 && f <= 120) || len(lim) > 5 {
			return nil, bad("minutes je nejvýš 6 hodnot od 1 do 120, třeba 5,10,15")
		}
		lim = append(lim, f)
	}
	slices.Sort(lim)
	var ras *Raster
	if pub {
		ras, err = sv.transitReach(p, lim)
	} else {
		opt, err := p.routeOpts(prof)
		if err != nil {
			return nil, err
		}
		if !opt.active {
			opt = nil
		} else if opt.kind != "fastest" || opt.avoid|opt.prefer != 0 || opt.hills > 0 {
			return nil, bad("dosah umí jen parametry, které mění čas nebo zakazují cesty (exclude, speed, bike, rozměry…), ne avoid, prefer, hills a type")
		}
		ras, err = sv.s.reachableFor(at, prof, lim[len(lim)-1]*60, p.Get("reverse") == "true", opt)
	}
	if err != nil {
		return nil, err
	}
	b := []byte(`{"type":"FeatureCollection","attribution":"` + attribution + `","features":[`)
	for i := len(lim) - 1; i >= 0; i-- { // od největší, aby se menší kreslily navrch
		if i < len(lim)-1 {
			b = append(b, ',')
		}
		b = append(b, fmt.Sprintf(`{"type":"Feature","properties":{"minutes":%g,"profile":"%s"},"geometry":{"type":"MultiPolygon","coordinates":[`, lim[i], map[bool]string{true: "transit", false: profName[prof]}[pub])...)
		var outer, holes [][]Pt
		for _, g := range ras.outline(uint32(lim[i] * 60000)) {
			if ringArea(g) < 0 {
				holes = append(holes, g)
			} else {
				outer = append(outer, g)
			}
		}
		for k, g := range outer {
			if k > 0 {
				b = append(b, ',')
			}
			b = jline(append(b, '['), g)
			pl := newPoly([][]Pt{g})
			for _, h := range holes {
				if pl != nil && pl.has(h[0]) {
					b = jline(append(b, ','), h)
				}
			}
			b = append(b, ']')
		}
		b = append(b, "]}}"...)
	}
	return rawBody{"application/geo+json; charset=utf-8", append(b, "]}"...)}, nil
}
func (sv *Server) along(p Params, r *http.Request) (any, error) {
	pts, err := p.pts("points", 2, 2)
	if err != nil {
		return nil, err
	}
	prof, err := p.profile()
	if err != nil {
		return nil, err
	}
	fs, err := needTags(p)
	if err != nil {
		return nil, err
	}
	keep, err := p.keep()
	if err != nil {
		return nil, err
	}
	det, err := p.num("detour", 300, 0, 3600)
	if err != nil {
		return nil, err
	}
	lim, err := p.num("limit", 50, 1, 200)
	if err != nil {
		return nil, err
	}
	res, leg, err := sv.s.along(pts[0], pts[1], prof, det, fs, keep, int(lim))
	if err != nil {
		return nil, err
	}
	return map[string]any{"results": res, "route": map[string]any{"distance_m": round(leg.M, 1), "duration_s": round(leg.Sec, 1), "geometry": lineString(leg.Geom)}, "attribution": attribution}, nil
}
func needTags(p Params) ([]*Filter, error) {
	fs, err := parseTags(p.Get("tags"))
	if err != nil {
		return nil, badParam("tags", "%v", err)
	}
	if len(fs) == 0 {
		return nil, badParam("tags", "chybí tags, například amenity=cafe")
	}
	return fs, nil
}
func (sv *Server) search(prefix bool) handler {
	return func(p Params, r *http.Request) (any, error) {
		o := SearchOpt{Prefix: prefix, Tags: p.Get("tags") == "true"}
		lim, err := p.num("limit", 10, 1, 50)
		if err != nil {
			return nil, err
		}
		o.Limit = int(lim)
		if p.Get("lat") != "" {
			at, err := p.pt("lat", "lon")
			if err != nil {
				return nil, err
			}
			o.Near = &at
		}
		if o.Box, err = p.box(); err != nil {
			return nil, err
		}
		q := p.Get("q")
		if strings.TrimSpace(q) == "" || len(q) > 300 {
			return nil, badParam("q", "chybí hledaný text q (nejvýš 300 znaků)")
		}
		res := sv.s.search(q, o)
		if res == nil {
			res = []*Place{}
		}
		return map[string]any{"results": res, "attribution": attribution}, nil
	}
}

// nominatim: odpověď ve tvaru, který čekají aplikace napsané proti Nominatimu.
func nominatim(x *Place) map[string]any {
	cls, typ, _ := strings.Cut(x.Kind, "=")
	a := map[string]string{"country_code": "cz"}
	for k, v := range map[string]string{"street": "road", "number": "house_number", "postcode": "postcode", "city": "city", "district": "county", "region": "state", "country": "country", "suburb": "suburb"} {
		if x.Address[k] != "" {
			a[v] = x.Address[k]
		}
	}
	f := func(v float64) string { return strconv.FormatFloat(v, 'f', 7, 64) }
	return map[string]any{"place_id": x.ID, "osm_type": x.Type, "osm_id": x.ID, "lat": f(x.Lat), "lon": f(x.Lon), "class": cls, "type": typ, "name": x.Name, "display_name": x.Label, "importance": round(x.Score/120, 4), "address": a,
		"boundingbox": []string{f(x.BBox[0]), f(x.BBox[2]), f(x.BBox[1]), f(x.BBox[3])}, "licence": attribution}
}
func (sv *Server) nomSearch(p Params, r *http.Request) (any, error) {
	q := p.Get("q")
	if q == "" {
		q = strings.TrimSpace(p.Get("street") + " " + p.Get("city") + " " + p.Get("postalcode"))
	}
	lim, err := p.num("limit", 10, 1, 50)
	if err != nil || q == "" || len(q) > 300 {
		return nil, bad("chybí q nebo neplatný limit")
	}
	out := []any{}
	for _, x := range sv.s.search(q, SearchOpt{Limit: int(lim)}) {
		out = append(out, nominatim(x))
	}
	return out, nil
}
func (sv *Server) nomReverse(p Params, r *http.Request) (any, error) {
	at, err := p.pt("lat", "lon")
	if err != nil {
		return nil, err
	}
	v := sv.s.reverse(at)
	x := v.Nearest
	if x == nil || *x.Dist > 60 && v.Road != nil {
		x = v.Road
	}
	if x == nil {
		x = v.Place
	}
	if x == nil {
		return map[string]string{"error": "Unable to geocode"}, nil
	}
	return nominatim(x), nil
}
func (sv *Server) reverse(p Params, r *http.Request) (any, error) {
	at, err := p.pt("lat", "lon")
	if err != nil {
		return nil, err
	}
	return sv.s.reverse(at), nil
}
func (sv *Server) near(p Params, r *http.Request) (any, error) {
	at, err := p.pt("lat", "lon")
	if err != nil {
		return nil, err
	}
	fs, err := needTags(p)
	if err != nil {
		return nil, err
	}
	keep, err := p.keep()
	if err != nil {
		return nil, err
	}
	lim, e1 := p.num("limit", 10, 1, 200)
	rad, e2 := p.num("radius", 5000, 1, 100000)
	if e1 != nil || e2 != nil {
		return nil, errors.Join(e1, e2)
	}
	res, err := sv.s.near(at, fs, int(lim), rad, keep)
	if err != nil {
		return nil, err
	}
	if res == nil {
		res = []*Place{}
	}
	return map[string]any{"results": res, "attribution": attribution}, nil
}
func (sv *Server) ask(p Params, r *http.Request) (any, error) {
	var near *Pt
	if p.Get("lat") != "" {
		at, err := p.pt("lat", "lon")
		if err != nil {
			return nil, err
		}
		near = &at
	}
	lim, err := p.num("limit", 30, 1, 100)
	if err != nil {
		return nil, err
	}
	if len(p.Get("q")) > 300 {
		return nil, bad("dotaz je příliš dlouhý")
	}
	a, err := sv.s.ask(p.Get("q"), near, int(lim))
	if err != nil {
		return nil, err
	}
	if a.Results == nil {
		a.Results = []*Place{}
	}
	return a, nil
}
func pathObj(r *http.Request) (uint8, int64, error) {
	t := slices.Index(typeName[:], r.PathValue("type"))
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if t < 0 || err != nil || id < 1 || id >= 1<<36 {
		return 0, 0, bad("adresa má tvar node|way|relation/číslo")
	}
	return uint8(t), id, nil
}
func (sv *Server) object(p Params, r *http.Request) (any, error) {
	t, id, err := pathObj(r)
	if err != nil {
		return nil, err
	}
	q := &Query{s: sv.s, nc: sv.s.seg.nodes.cursor()}
	if v := p.Get("at"); v != "" {
		at, ok := parseTime(v)
		if !ok {
			return nil, bad("at je čas, třeba 2026-12-18T10:00:00Z nebo 24h")
		}
		if q.past, err = sv.s.past(at); err != nil {
			return nil, err
		}
	}
	o := q.get(t, id)
	if o == nil {
		return nil, apiErr{code: 404, msg: "objekt v datech není"}
	}
	return rawBody{"application/geo+json; charset=utf-8", feature(nil, o, true, q.member)}, nil
}

// ---- Historie
var actName = map[uint32]string{1: "create", 2: "modify", 3: "delete", 4: "geometry"}

func objOut(o *Obj) json.RawMessage {
	if o == nil {
		return json.RawMessage("null")
	}
	return objJSON(nil, o, OutMode{Tags: true, Refs: true, Full: true, Meta: true, Geom: true}, func(Member) *Obj { return nil })
}
func tagDiff(a, b *Obj) map[string][2]*string {
	d := map[string][2]*string{}
	if a == nil || b == nil {
		return d
	}
	for _, t := range a.Tags {
		if v := b.Get(t.K); v != t.V {
			o, n := t.V, v
			d[t.K] = [2]*string{&o, &n}
			if v == "" {
				d[t.K] = [2]*string{&o, nil}
			}
		}
	}
	for _, t := range b.Tags {
		if a.Get(t.K) == "" {
			n := t.V
			d[t.K] = [2]*string{nil, &n}
		}
	}
	return d
}

// history spojí vlastní záznam s kompletní historií z OSM API.
func (sv *Server) history(p Params, r *http.Request) (any, error) {
	t, id, err := pathObj(r)
	if err != nil {
		return nil, err
	}
	k := okey(t, id)
	local := []any{}
	sv.s.mu.RLock()
	ver := int32(0)
	if o := sv.s.Get(t, id); o != nil {
		ver = o.Ver
	}
	sv.s.hist.each(0, func(e HEntry) bool {
		if e.Act != 255 && e.Key == k {
			if a, b, err := sv.s.hist.load(e); err == nil {
				local = append(local, map[string]any{"time": iso(e.Time), "action": actName[e.Act], "tags_changed": tagDiff(a, b), "object": objOut(b)})
			}
		}
		return true
	})
	sv.s.mu.RUnlock()
	out := map[string]any{"type": typeName[t], "id": id, "local": local, "local_from": iso(sv.s.seg0()), "attribution": attribution}
	if p.Get("full") == "false" {
		return out, nil
	}
	ck := fmt.Sprintf("%d/%d/%d", t, id, ver)
	if v, ok := sv.up.Load(ck); ok {
		out["versions"] = v
		return out, nil
	}
	select {
	case sv.upSlots <- struct{}{}:
		defer func() { <-sv.upSlots }()
	case <-time.After(5 * time.Second):
		return nil, apiErr{code: 503, msg: "historie je právě vytížená, zkus to za chvíli"}
	}
	b, err := fetchOnce(fmt.Sprintf("https://api.openstreetmap.org/api/0.6/%s/%d/history.json", typeName[t], id))
	var doc struct {
		Elements []map[string]any `json:"elements"`
	}
	d := json.NewDecoder(bytes.NewReader(b))
	d.UseNumber()
	if err != nil || d.Decode(&doc) != nil {
		out["versions_error"] = "kompletní historie z openstreetmap.org teď není dostupná"
		return out, nil
	}

	n := 0
	sv.up.Range(func(any, any) bool { n++; return true })
	if n > 2000 {
		sv.up.Clear()
	}
	sv.up.Store(ck, doc.Elements)
	out["versions"] = doc.Elements
	return out, nil
}
func (sv *Server) status(p Params, r *http.Request) (any, error) {
	s := sv.s
	var tinfo any
	if t := s.transit.Load(); t != nil {
		tinfo = map[string]any{"stops": len(t.stops), "trips": len(t.trips), "updated": t.Modified}
	}
	upd := map[string]any{}
	if u := s.upd.Load(); u != nil {
		upd["source"], upd["checked_at"] = u.Source, iso(u.At)
		if u.Err != "" {
			upd["error"] = u.Err
		}
	}
	var m runtime.MemStats

	runtime.ReadMemStats(&m)
	disk := int64(0)
	if d, err := os.ReadDir(s.seg.dir); err == nil {
		for _, f := range d {
			if i, err := f.Info(); err == nil {
				disk += i.Size()
			}
		}
	}
	return map[string]any{"data_time": iso(s.time), "lag_s": time.Now().Unix() - s.time, "sequence": s.seq, "objects": s.seg.Meta.Objects, "nodes": s.seg.nodes.n, "live_changes": len(s.delta), "history_from": iso(s.seg0()), "history_entries": s.hist.n,
		"routing": s.graph != nil, "stats": s.stats.Load() != nil, "timetables": tinfo, "authors": s.users.Load() != nil, "update": upd, "heap_mb": m.HeapInuse >> 20, "heap_live_mb": liveHeap() >> 20, "memory_limit_mb": memLimitMB(), "segment_mb": disk >> 20, "requests": sv.served.Load(), "uptime_s": int(time.Since(sv.started).Seconds()), "attribution": attribution}, nil
}

var reQLTimeout = regexp.MustCompile(`\[timeout:\s*(\d+)\s*\]`)
var reAsset = regexp.MustCompile(`"/assets/([a-z.]+)"`)

func assetHash(f string) string {
	b, err := web.ReadFile("web/" + f)
	if err != nil {
		return ""
	}
	return fmt.Sprintf("%x", sha256.Sum256(b))[:10]
}
func assetVersions(page string) []byte {
	b, _ := web.ReadFile("web/" + page)
	b = bytes.Replace(b, []byte("</title>"), []byte(`</title><link rel="manifest" href="/manifest.webmanifest"><link rel="icon" href="/assets/icon-192.png"><link rel="apple-touch-icon" href="/assets/icon-192.png"><meta name="theme-color" content="#0b6b3a">`), 1)
	return reAsset.ReplaceAllFunc(b, func(m []byte) []byte {
		f := string(reAsset.FindSubmatch(m)[1])
		return []byte(`"/assets/` + f + "?v=" + assetHash(f) + `"`)
	})
}
func (sv *Server) mux() http.Handler {
	m := http.NewServeMux()
	m.HandleFunc("/api/interpreter", sv.api(2, true, true, sv.ql))
	m.HandleFunc("/v1/query", sv.api(2, true, true, sv.ql))
	m.HandleFunc("/v1/search", sv.api(1, true, true, sv.search(false)))
	m.HandleFunc("/v1/suggest", sv.api(.4, true, true, sv.search(true)))
	m.HandleFunc("/v1/reverse", sv.api(1, true, true, sv.reverse))
	m.HandleFunc("/v1/near", sv.api(1, true, true, sv.near))
	m.HandleFunc("/v1/route", sv.api(1, true, true, sv.route))
	m.HandleFunc("/v1/profiles", sv.api(.1, true, false, sv.profilesAPI))
	m.HandleFunc("/v1/transit", sv.api(3, true, true, sv.transitPlan))
	m.HandleFunc("/v1/departures", sv.api(1, true, true, sv.departures))
	m.HandleFunc("/v1/stops", sv.api(.5, true, true, sv.transitStops))
	m.HandleFunc("/v1/elevation", sv.api(1, true, true, sv.elevation))
	m.HandleFunc("/v1/matrix", sv.api(5, true, true, sv.matrix))
	m.HandleFunc("/v1/reach", sv.api(2, true, true, sv.reach))
	m.HandleFunc("/v1/along", sv.api(3, true, true, sv.along))
	m.HandleFunc("/v1/ask", sv.api(2, false, true, sv.ask))
	m.HandleFunc("/v1/object/{type}/{id}", sv.api(1, true, true, sv.object))
	m.HandleFunc("/v1/history/{type}/{id}", sv.api(3, false, false, sv.history))
	m.HandleFunc("/v1/changes", sv.api(2, true, true, sv.changes))
	m.HandleFunc("/v1/changes/points", sv.api(3, true, true, sv.changePoints))
	m.HandleFunc("/v1/feed", sv.api(2, true, true, sv.feed))
	m.HandleFunc("/v1/qa", sv.api(4, true, true, sv.qa))
	m.HandleFunc("/openapi.json", sv.api(1, true, false, openAPI))
	m.HandleFunc("/v1/status", sv.api(.2, false, true, sv.status))
	m.HandleFunc("/v1/health", sv.health)
	m.HandleFunc("/mcp", sv.mcp)
	m.HandleFunc("/v1/usage", sv.api(.2, false, false, sv.usage))
	m.HandleFunc("/v1/stats", sv.api(1, true, true, sv.statsArea))
	m.HandleFunc("/v1/stats/areas", sv.api(.4, true, true, sv.statsAreas))
	m.HandleFunc("/v1/stats/rank", sv.api(2, true, true, sv.statsRank))
	m.HandleFunc("/v1/stats/shapes", sv.api(3, true, true, sv.statsShapes))
	m.HandleFunc("/v1/stats/trend", sv.api(1, true, true, sv.statsTrend))
	m.HandleFunc("/v1/stats/contributors", sv.api(1, true, false, sv.contributors))
	m.HandleFunc("/v1/quality", sv.api(2, true, true, sv.quality))
	m.HandleFunc("/v1/quality/rank", sv.api(2, true, true, sv.qualityRank))
	m.HandleFunc("/v1/weekly", sv.api(4, true, true, sv.weeklyAPI))
	m.HandleFunc("/v1/weekly/feed", sv.api(4, true, true, sv.weeklyFeed))
	m.HandleFunc("/v1/tags", sv.api(1, true, true, sv.tagKeys))
	m.HandleFunc("/v1/tags/info", sv.api(3, true, true, sv.tagInfo))
	m.HandleFunc("/v1/tags/rising", sv.api(3, false, true, sv.tagRising))
	m.HandleFunc("/v1/tags/typos", sv.api(3, false, true, sv.tagTypos))
	m.HandleFunc("/api/4/", sv.api(1, true, true, sv.taginfo4))
	m.HandleFunc("/api/status", sv.api(.2, false, false, sv.ovStatus))
	m.HandleFunc("/search", sv.api(1, true, true, sv.nomSearch))
	m.HandleFunc("/reverse", sv.api(1, true, true, sv.nomReverse))
	m.HandleFunc("/route/v1/", sv.api(1, true, true, sv.osrm))
	page := func(f string) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			b := assetVersions(f)
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.Header().Set("Cache-Control", "no-cache")
			w.Write(b)
		}
	}
	m.HandleFunc("GET /{$}", page("index.html"))
	m.HandleFunc("GET /docs", page("docs.html"))
	m.HandleFunc("GET /analyzy", page("analyzy.html"))
	m.HandleFunc("GET /tagy", page("tagy.html"))
	m.HandleFunc("GET /tyden", page("tyden.html"))
	m.HandleFunc("GET /embed", func(w http.ResponseWriter, r *http.Request) { // táž mapa bez ovládání, smí do cizích stránek
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-cache")
		w.Write(bytes.Replace(assetVersions("index.html"), []byte(`<body class="full">`), []byte(`<body class="full embed">`), 1))
	})
	file := func(path, name, typ string) {
		m.HandleFunc("GET "+path, func(w http.ResponseWriter, r *http.Request) {
			b, _ := web.ReadFile("web/" + name)
			w.Header().Set("Content-Type", typ)
			w.Header().Set("Cache-Control", "no-cache")
			w.Header().Set("Access-Control-Allow-Origin", "*")
			w.Header().Set("Cross-Origin-Resource-Policy", "cross-origin")
			w.Write(b)
		})
	}
	file("/sw.js", "sw.js", "text/javascript; charset=utf-8")
	file("/embed.js", "embed.js", "text/javascript; charset=utf-8")
	file("/manifest.webmanifest", "manifest.webmanifest", "application/manifest+json; charset=utf-8")
	file("/lib/greenapi.mjs", "lib/greenapi.mjs", "text/javascript; charset=utf-8")
	file("/lib/greenapi.d.ts", "lib/greenapi.d.ts", "text/plain; charset=utf-8")
	file("/lib/greenapi.py", "lib/greenapi.py", "text/x-python; charset=utf-8")
	m.HandleFunc("GET /lib/greenapi.js", func(w http.ResponseWriter, r *http.Request) { // táž knihovna pro běžný <script>
		b, _ := web.ReadFile("web/lib/greenapi.mjs")
		b = bytes.ReplaceAll(bytes.Replace(b, []byte("export default GreenAPI;"), nil, 1), []byte("export class"), []byte("class"))
		w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
		w.Header().Set("Cache-Control", "no-cache")
		w.Header().Set("Access-Control-Allow-Origin", "*")
		w.Header().Set("Cross-Origin-Resource-Policy", "cross-origin")
		fmt.Fprintf(w, "(() => {\n%s\nGreenAPI.Error = GreenError;\nglobalThis.GreenAPI = GreenAPI;\n})();\n", b)
	})
	m.HandleFunc("GET /assets/{f}", func(w http.ResponseWriter, r *http.Request) {
		b, err := web.ReadFile("web/" + r.PathValue("f"))
		if err != nil {
			sv.fail(w, 404, "soubor tu není")
			return
		}
		c := cached{typ: "text/css; charset=utf-8"}
		if strings.HasSuffix(r.PathValue("f"), ".json") {
			c.typ = "application/json; charset=utf-8"
		}
		if strings.HasSuffix(r.PathValue("f"), ".js") {
			c.typ = "text/javascript; charset=utf-8"
		}
		if strings.HasSuffix(r.PathValue("f"), ".png") {
			w.Header().Set("Content-Type", "image/png")
			w.Write(b)
			return
		}
		var z bytes.Buffer
		g := gzip.NewWriter(&z)
		g.Write(b)
		g.Close()
		c.body = z.Bytes()
		// Adresa ve stránce nese otisk obsahu, jen taková se smí uložit natrvalo. Jinak by se k nové stránce načetl starý skript.
		if v := r.URL.Query().Get("v"); v != "" && v == assetHash(r.PathValue("f")) {
			w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
		} else {
			w.Header().Set("Cache-Control", "no-cache")
		}
		sv.send(w, r, c)
	})
	m.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		sv.fail(w, 404, "taková adresa tu není, přehled je na /docs")
	})
	return m
}
func serve(data, addr string, perMin float64, compactAt int, follow bool) {
	s, err := openStore(data)
	must(err)
	sv := &Server{s: s, slots: make(chan struct{}, 2*runtime.GOMAXPROCS(0)+2), perMin: perMin, upSlots: make(chan struct{}, 2), heavy: make(chan struct{}, 2), started: time.Now(), keys: openKeys(data)}
	handover := os.Getenv("HANDOVER") != ""
	load := func() {
		s.openGraph()
		s.openStats()
		debug.FreeOSMemory()
	}
	if handover { // stará verze zatím obsluhuje dotazy, nová se ozve až hotová
		s.users.Store(openUsers(data))
		if os.Getenv("DEM") != "0" && fetchDEM(data) > 0 {
			s.dem = openDEM(data)
		}
		load()
		go s.keepStats()
	} else {
		go func() {
			load() // trasy hned, výšky se případně stáhnou na pozadí a použijí se po příští výměně verze
			s.snapshot()
			if os.Getenv("DEM") != "0" && fetchDEM(data) > 0 {
				log.Print("výšky stažené, použijí se po příští výměně verze")
			}
			s.keepStats()
		}()
	}
	go s.keepQuick()
	go s.keepCond()
	go s.keepAlt()
	if follow {
		go s.follow(compactAt)
	}
	go s.keepUsers()
	if t, err := openTransit(data + "/transit.bin"); err == nil {
		s.transit.Store(t)
	}
	go s.keepTransit()
	go func() {
		for range time.Tick(10 * time.Minute) {
			if !s.paused.Load() {
				sv.keys.save(data)
			}
			sv.limits.Range(func(k, v any) bool {
				b := v.(*bucket)
				b.mu.Lock()
				if time.Since(b.t) > 5*time.Minute {
					sv.limits.Delete(k)
				}
				b.mu.Unlock()
				return true
			})
		}
	}()
	sv.root = sv.mux()
	h := &http.Server{Addr: addr, Handler: sv.root, ReadHeaderTimeout: 10 * time.Second, ReadTimeout: 30 * time.Second, WriteTimeout: 200 * time.Second, IdleTimeout: 120 * time.Second, MaxHeaderBytes: 64 << 10}
	log.Printf("GreenAPI běží na %s, data k %s", addr, iso(s.time))
	ln, err := listen(addr)
	must(err)
	sig := make(chan os.Signal, 4)
	signal.Notify(sig, syscall.SIGUSR1, syscall.SIGUSR2, syscall.SIGTERM, syscall.SIGINT)
	done := make(chan struct{})
	var draining, handed atomic.Bool
	mux := h.Handler
	h.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if draining.Load() {
			w.Header().Set("Connection", "close")
		}
		mux.ServeHTTP(w, r)
	})
	go func() {
		for x := range sig {
			switch x {
			case syscall.SIGUSR1:
				s.pause()
				handed.Store(true)
				sv.keys.save(data)
				shrinkMemory() // nástupce potřebuje paměť na načtení, tento proces už jen dosluhuje
				tell("paused")
			case syscall.SIGUSR2:
				s.paused.Store(false)
				handed.Store(false)
				restoreMemory()
			default: // dokončí rozpracované odpovědi
				if !handed.Load() {
					sv.keys.save(data)
				}
				draining.Store(true) // nová spojení bere nástupce, stávající klienti dostanou Connection: close
				ln.Close()
				if handed.Load() {
					time.Sleep(4 * time.Second)
				}
				ctx, stop := context.WithTimeout(context.Background(), 30*time.Second)
				h.Shutdown(ctx)
				stop()
				close(done)
				return
			}
		}
	}()
	tell("ready")
	if err = h.Serve(ln); err != http.ErrServerClosed && !draining.Load() {
		log.Fatal(err)
	}
	<-done
}
