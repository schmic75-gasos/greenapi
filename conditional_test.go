package main

import (
	"testing"
	"time"
)

func TestCondActive(t *testing.T) {
	at := func(s string) time.Time { x, _ := time.ParseInLocation("2006-01-02 15:04", s, zonePrague); return x }
	cases := []struct {
		cond, when  string
		want, known bool
	}{
		{"Mo-Fr 07:00-19:00", "2026-12-23 08:00", true, true},  // středa
		{"Mo-Fr 07:00-19:00", "2026-12-26 08:00", false, true}, // sobota
		{"22:00-06:00", "2026-12-23 23:30", true, true},
		{"22:00-06:00", "2026-12-24 05:30", true, true},
		{"22:00-06:00", "2026-12-24 12:00", false, true},
		{"2026 Jul 1-2026 Aug 15", "2026-07-20 12:00", true, true},
		{"2026 Jul 1-2026 Aug 15", "2026-08-16 12:00", false, true},
		{"2024 May 13-2024 June 30", "2026-06-01 12:00", false, true},
		{"Nov 1-Mar 31", "2026-12-24 12:00", true, true},
		{"Nov 1-Mar 31", "2026-07-01 12:00", false, true},
		{"Nov-Mar", "2026-02-10 12:00", true, true},
		{"Dec 24", "2026-12-24 10:00", true, true},
		{"Jul-Aug Sa,Su 09:00-17:00", "2026-07-04 10:00", true, true},
		{"Jul-Aug Sa,Su 09:00-17:00", "2026-07-06 10:00", false, true},
		{"weight > 7.5", "2026-12-23 08:00", false, true},
		{"weight<20", "2026-12-23 08:00", true, true},
		{"wet", "2026-12-23 08:00", false, false},
		{"Mo-Su 5:00-19:00; PH off", "2026-12-23 08:00", true, true},
	}
	for _, c := range cases {
		got, known := condActive(c.cond, at(c.when), defaultCar)
		if got != c.want || known != c.known {
			t.Errorf("%q v %s: %v/%v, čekám %v/%v", c.cond, c.when, got, known, c.want, c.known)
		}
	}
	r := parseCond("no @ (Mo-Fr 07:00-19:00; Sa 08:00-12:00); delivery @ (19:00-07:00)")
	if len(r) != 2 || r[0].Cond != "Mo-Fr 07:00-19:00; Sa 08:00-12:00" || r[1].Value != "delivery" {
		t.Errorf("parseCond: %+v", r)
	}
}
