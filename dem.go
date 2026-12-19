package main

import (
	"bytes"
	"compress/gzip"
	"encoding/binary"
	"fmt"
	"io"
	"log"
	"math"
	"os"
	"time"
)

// Výškový model: dlaždice 1 × 1 stupeň po jedné úhlové vteřině, mapované z disku.
const demN = 3601
const demURL = "https://s3.amazonaws.com/elevation-tiles-prod/skadi"

type DEM struct{ tiles map[[2]int][]byte }

func demName(la, lo int) string { return fmt.Sprintf("N%02dE%03d", la, lo) }
func openDEM(dir string) *DEM {
	d := &DEM{tiles: map[[2]int][]byte{}}
	for la := 48; la <= 51; la++ {
		for lo := 12; lo <= 18; lo++ {
			if b, err := mmap(dir + "/dem/" + demName(la, lo) + ".hgt"); err == nil && len(b) == demN*demN*2 {
				d.tiles[[2]int{la, lo}] = b
			}
		}
	}
	if len(d.tiles) == 0 {
		return nil
	}
	return d
}

// at vrátí výšku v metrech s plynulým přechodem mezi body mřížky. NaN = mimo model.
func (d *DEM) at(p Pt) float64 {
	if d == nil || p.Lat == noCoord {
		return math.NaN()
	}
	la, lo := float64(p.Lat)/1e7, float64(p.Lon)/1e7
	y0, x0 := math.Floor(la), math.Floor(lo)
	b := d.tiles[[2]int{int(y0), int(x0)}]
	if b == nil {
		return math.NaN()
	}
	y, x := (1-(la-y0))*(demN-1), (lo-x0)*(demN-1)
	r, c := min(int(y), demN-2), min(int(x), demN-2)
	fy, fx := y-float64(r), x-float64(c)
	v := func(r, c int) float64 {
		h := int16(binary.BigEndian.Uint16(b[2*(r*demN+c):]))
		if h < -500 {
			return math.NaN()
		}
		return float64(h)
	}
	return (v(r, c)*(1-fx)+v(r, c+1)*fx)*(1-fy) + (v(r+1, c)*(1-fx)+v(r+1, c+1)*fx)*fy
}

// climb sečte stoupání a klesání. Výkyvy pod práh jsou šum modelu, ne kopec.
func climb(h []float64, step float64) (up, down float64) {
	ref := math.NaN()
	for _, v := range h {
		if math.IsNaN(v) {
			continue
		}
		if math.IsNaN(ref) {
			ref = v
		}
		if d := v - ref; d >= step {
			up, ref = up+d, v
		} else if d <= -step {
			down, ref = down-d, v
		}
	}
	return
}

// sample vrátí výšky podél čáry po zadané vzdálenosti, vždy včetně obou konců.
func (d *DEM) sample(l []Pt, every float64) (dist, h []float64) {
	total, acc := 0.0, 0.0
	for i, p := range l {
		if i == 0 {
			dist, h = append(dist, 0), append(h, d.at(p))
			continue
		}
		m := distM(l[i-1], p)
		for m > 0 && acc+m >= every {
			f := (every - acc) / m
			q := lerp(l[i-1], p, f)
			total += every - acc
			dist, h = append(dist, total), append(h, d.at(q))
			l[i-1], m, acc = q, m*(1-f), 0
		}
		total, acc = total+m, acc+m
	}
	if n := len(l); n > 1 && acc > 0 {
		dist, h = append(dist, total), append(h, d.at(l[n-1]))
	}
	return
}

// fetchDEM stáhne chybějící dlaždice. Zápis je přes přejmenování, takže napůl stažená nikdy nevznikne.
func fetchDEM(dir string) (n int) {
	must(os.MkdirAll(dir+"/dem", 0o755))
	for la := 48; la <= 51; la++ {
		for lo := 12; lo <= 18; lo++ {
			name := demName(la, lo)
			path := dir + "/dem/" + name + ".hgt"
			if st, err := os.Stat(path); err == nil && st.Size() == demN*demN*2 {
				continue
			}
			b, err := fetchBig(fmt.Sprintf("%s/N%02d/%s.hgt.gz", demURL, la, name))
			if err == nil {
				var z *gzip.Reader
				if z, err = gzip.NewReader(bytes.NewReader(b)); err == nil {
					b, err = io.ReadAll(z)
				}
			}
			if err != nil || len(b) != demN*demN*2 {
				log.Printf("výšky %s se nepodařilo stáhnout: %v", name, err)
				continue
			}
			if os.WriteFile(path+".new", b, 0o644) == nil && os.Rename(path+".new", path) == nil {
				n++
			}
		}
	}
	return
}
func fetchBig(url string) (b []byte, err error) {
	c := *client
	c.Timeout = 5 * time.Minute
	r, err := c.Get(url)
	if err != nil {
		return nil, err
	}
	defer r.Body.Close()
	if r.StatusCode != 200 {
		return nil, fmt.Errorf("%s: %s", url, r.Status)
	}
	return io.ReadAll(r.Body)
}
