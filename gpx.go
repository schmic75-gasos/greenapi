package main

import (
	"bytes"
	"encoding/xml"
	"fmt"
	"math"
)

// routeGPX zapíše trasu jako GPX 1.1: zadané body jako wpt, cestu jako trk.
// Když jsou stažené výšky, má každý bod trasy i <ele>.
func (s *Store) routeGPX(pts []Pt, geom []Pt, profile string, r routeOut) []byte {
	var b bytes.Buffer
	esc := func(v string) string { var x bytes.Buffer; xml.EscapeText(&x, []byte(v)); return x.String() }
	ll := func(q Pt) string { return fmt.Sprintf(`lat="%.7f" lon="%.7f"`, float64(q.Lat)/1e7, float64(q.Lon)/1e7) }
	ele := func(q Pt) string {
		if s.dem == nil {
			return ""
		}
		if h := s.dem.at(q); !math.IsNaN(h) {
			return fmt.Sprintf("<ele>%.1f</ele>", h)
		}
		return ""
	}
	name := fmt.Sprintf("Trasa %s, %.1f km, %.0f min", profile, r.Distance/1000, r.Duration/60)
	fmt.Fprintf(&b, "<?xml version=\"1.0\" encoding=\"UTF-8\"?>\n<gpx version=\"1.1\" creator=\"GreenAPI\" xmlns=\"http://www.topografix.com/GPX/1/1\">\n")
	fmt.Fprintf(&b, "<metadata><name>%s</name><copyright author=\"přispěvatelé OpenStreetMap\"><license>https://opendatacommons.org/licenses/odbl/1-0/</license></copyright></metadata>\n", esc(name))
	for i, q := range pts {
		n := fmt.Sprintf("Zastávka %d", i)
		switch i {
		case 0:
			n = "Start"
		case len(pts) - 1:
			n = "Cíl"
		}
		fmt.Fprintf(&b, "<wpt %s>%s<name>%s</name></wpt>\n", ll(q), ele(q), esc(n))
	}
	fmt.Fprintf(&b, "<trk><name>%s</name><type>%s</type><trkseg>\n", esc(name), esc(profile))
	for _, q := range geom {
		fmt.Fprintf(&b, "<trkpt %s>%s</trkpt>\n", ll(q), ele(q))
	}
	b.WriteString("</trkseg></trk>\n</gpx>\n")
	return b.Bytes()
}
