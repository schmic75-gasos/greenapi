package main

import (
	"strconv"
	"strings"
)

// Profily: rychlost v km/h pro každý směr cesty, 0 = průjezd není možný.
const (
	CAR = iota
	BIKE
	FOOT
)

var profName = []string{"car", "bike", "foot"}

type Speeds [3]uint8

var carSpeed = map[string]uint8{"motorway": 105, "motorway_link": 55, "trunk": 80, "trunk_link": 45, "primary": 64, "primary_link": 45, "secondary": 57, "secondary_link": 38, "tertiary": 48, "tertiary_link": 33, "unclassified": 38, "residential": 25, "living_street": 10, "service": 14, "road": 30}
var bikeSpeed = map[string]uint8{"cycleway": 19, "primary": 14, "primary_link": 13, "secondary": 16, "secondary_link": 14, "tertiary": 17, "tertiary_link": 16, "unclassified": 18, "residential": 17, "living_street": 14, "service": 14, "road": 15, "track": 13, "path": 9, "pedestrian": 8, "footway": 0, "bridleway": 8, "trunk": 11}
var footNo = map[string]bool{"motorway": true, "motorway_link": true, "trunk": true, "trunk_link": true, "construction": true, "proposed": true, "raceway": true, "abandoned": true, "razed": true, "corridor": false, "bus_guideway": true, "platform": false}

func allowed(v string) int { // 1 ano, -1 ne, 0 neurčeno
	switch v {
	case "yes", "designated", "permissive", "destination", "customers", "official", "delivery":
		return 1
	case "no", "private", "use_sidepath", "agricultural", "forestry", "military", "emergency", "permit":
		return -1
	}
	return 0
}
func waySpeeds(o *Obj) (f, b Speeds) {
	h := o.Get("highway")
	if h == "" {
		if o.Get("route") == "ferry" {
			f[FOOT], f[BIKE] = 5, 5
			if allowed(o.Get("motor_vehicle")) == 1 || allowed(o.Get("motorcar")) == 1 {
				f[CAR] = 5
			}
			return f, f
		}
		return
	}
	if o.Get("area") == "yes" && h != "pedestrian" {
		return
	}
	acc := func(keys ...string) int {
		r := allowed(o.Get("access"))
		for _, k := range keys {
			if a := allowed(o.Get(k)); a != 0 {
				r = a
			}
		}
		return r
	}
	// auto
	s := carSpeed[h]
	a := acc("vehicle", "motor_vehicle", "motorcar")
	if h == "track" && a == 1 {
		s = 15
	}
	if a >= 0 && s > 0 {
		if m := maxspeed(o.Get("maxspeed")); m > 0 {
			if l := m * 80 / 100; int(s) > l || m >= 50 && h != "service" && h != "residential" {
				s = uint8(min(l, 125))
			}
		}
		switch o.Get("surface") {
		case "unpaved", "gravel", "ground", "dirt", "grass", "fine_gravel", "compacted", "pebblestone":
			s = min(s, 30)
		case "sett", "cobblestone", "unhewn_cobblestone":
			s = min(s, 40)
		}
		if o.Get("motor_vehicle") == "destination" || o.Get("access") == "destination" || o.Get("vehicle") == "destination" {
			s = max(s/3, 5) // smí se tam jen k cíli, proto je průjezd nevýhodný
		}
		if sv := o.Get("service"); sv == "parking_aisle" || sv == "driveway" || sv == "drive-through" {
			s = min(s, 8)
		}
		f[CAR], b[CAR] = s, s
	}
	// kolo
	s = bikeSpeed[h]
	a = acc("vehicle", "bicycle")
	if h == "footway" && a == 1 && o.Get("bicycle") != "" {
		s = 12
	}
	if h == "path" && o.Get("bicycle") == "designated" {
		s = 18
	}
	if h == "pedestrian" && o.Get("bicycle") == "no" || h == "steps" || o.Get("motorroad") == "yes" {
		s = 0
	}
	if a >= 0 && s > 0 {
		switch o.Get("tracktype") {
		case "grade1":
			s = 16
		case "grade3":
			s = min(s, 11)
		case "grade4", "grade5":
			s = min(s, 7)
		}
		switch o.Get("surface") {
		case "ground", "dirt", "grass", "mud", "sand", "pebblestone", "cobblestone", "unhewn_cobblestone":
			s = min(s, 9)
		}
		f[BIKE], b[BIKE] = s, s
	}
	// pěšky
	if no, _ := footNo[h]; !no && acc("foot") >= 0 || o.Get("foot") == "yes" || o.Get("foot") == "designated" {
		s = 5
		if h == "steps" {
			s = 3
		}
		if (h == "primary" || h == "secondary") && o.Get("sidewalk") == "" {
			s = 4
		}
		f[FOOT], b[FOOT] = s, s
	}
	ow := o.Get("oneway")
	if ow == "" && (o.Get("junction") == "roundabout" || o.Get("junction") == "circular" || h == "motorway") {
		ow = "yes"
	}
	switch ow {
	case "yes", "true", "1":
		b[CAR], b[BIKE] = 0, 0
	case "-1", "reverse":
		f[CAR], f[BIKE] = 0, 0
	}
	if o.Get("oneway:bicycle") == "no" || strings.HasPrefix(o.Get("cycleway"), "opposite") {
		s = max(f[BIKE], b[BIKE])
		f[BIKE], b[BIKE] = s, s
	}
	return
}
func maxspeed(v string) int {
	switch v {
	case "":
		return 0
	case "CZ:urban":
		return 50
	case "CZ:rural":
		return 90
	case "CZ:motorway":
		return 130
	case "CZ:trunk":
		return 110
	case "walk":
		return 7
	}
	n, _ := strconv.Atoi(strings.TrimSpace(strings.TrimSuffix(v, "km/h")))
	if n < 5 || n > 200 {
		return 0
	}
	return n
}

// barrierBlocks: které profily závora nebo sloupek zastaví.
func barrierBlocks(o *Obj) (x [3]bool) {
	switch o.Get("barrier") {
	case "bollard", "block", "cycle_barrier", "motorcycle_barrier", "jersey_barrier", "log", "stile", "kissing_gate", "turnstile", "debris", "planter", "full-height_turnstile":
		x[CAR] = true
	case "gate", "lift_gate", "swing_gate", "chain", "sliding_gate", "":
	default:
		return
	}
	g := allowed(o.Get("access"))
	for p, ks := range [3][]string{{"vehicle", "motor_vehicle", "motorcar"}, {"vehicle", "bicycle"}, {"foot"}} {
		a := g
		for _, k := range ks {
			if v := allowed(o.Get(k)); v != 0 {
				a = v
			}
		}
		if a != 0 {
			x[p] = a < 0
		}
	}
	return
}
