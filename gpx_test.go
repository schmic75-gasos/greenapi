package main

import (
	"encoding/xml"
	"strings"
	"testing"
)

func TestRouteGPX(t *testing.T) {
	s := &Store{}
	pts := []Pt{mkPt(49.7475, 13.3776), mkPt(49.4405, 12.9305)}
	b := s.routeGPX(pts, []Pt{pts[0], mkPt(49.6, 13.1), pts[1]}, "bike", routeOut{Distance: 54000, Duration: 3600})
	var g struct {
		Wpt []struct {
			Name string `xml:"name"`
		} `xml:"wpt"`
		Trk struct {
			Pts []struct {
				Lat float64 `xml:"lat,attr"`
			} `xml:"trkseg>trkpt"`
		} `xml:"trk"`
	}
	if err := xml.Unmarshal(b, &g); err != nil {
		t.Fatal(err)
	}
	if len(g.Wpt) != 2 || g.Wpt[1].Name != "Cíl" || len(g.Trk.Pts) != 3 || g.Trk.Pts[0].Lat != 49.7475 {
		t.Errorf("nečekané GPX: %+v", g)
	}
	if !strings.Contains(string(b), "opendatacommons.org") {
		t.Error("chybí licence dat")
	}
}
