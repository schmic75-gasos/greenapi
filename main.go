package main

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"fmt"
	"log"
	"os"
	"strconv"
	"time"
)

func main() {
	log.SetFlags(log.Ltime)
	switch os.Args[1] {
	case "import":
		seq, _ := strconv.ParseInt(os.Args[4], 10, 64)
		ts, _ := parseTime(os.Args[5])
		importPBF(os.Args[2], os.Args[3], seq, ts, os.Args[6], 128<<20)
	case "serve":
		perMin, _ := strconv.ParseFloat(env("RATE_PER_MIN", "600"), 64)
		at, _ := strconv.Atoi(env("COMPACT_AT", "250000"))
		serve(os.Args[2], env("ADDR", ":8080"), perMin, at, env("FOLLOW", "1") == "1")
	case "key":
		keyCommand(os.Args[2:])
	case "front":
		front(os.Args[2], env("ADDR", ":8080"))
	case "ql":
		t0 := time.Now()
		s, err := openStore(os.Args[2])
		must(err)
		fmt.Fprintln(os.Stderr, "otevření", time.Since(t0), "dávka", s.seq)
		for _, src := range os.Args[3:] {
			w := bufio.NewWriter(os.Stdout)
			var d time.Duration
			for i := 0; i < 2; i++ {
				t0 = time.Now()
				q, err := s.runQL(src, 60*time.Second, 2000000, func(q *Query) (Writer, error) {
					if i == 0 {
						return &jsonWriter{w: bufio.NewWriter(devnull{})}, nil
					}
					return &jsonWriter{w: w}, nil
				})
				d = time.Since(t0)
				if err != nil {
					fmt.Println("CHYBA", err)
					break
				}
				if i == 1 {
					fmt.Fprintf(w, "\n-- %s, prošlo %d\n", d, q.examined)
				}
			}
			w.Flush()
		}
	case "catchup":
		s, err := openStore(os.Args[2])
		must(err)
		n, _ := strconv.Atoi(os.Args[3])
		t0 := time.Now()
		k, err := s.catchUp(n)
		fmt.Println(k, "dávek za", time.Since(t0), err, "delta", len(s.delta), "uzly", len(s.nloc), "čas", iso(s.time))
	case "gtfs":
		must(importGTFS(os.Args[2], os.Args[3], time.Now().In(zonePrague), os.Args[4]))
	case "users":
		seq, _ := strconv.ParseInt(os.Args[4], 10, 64)
		importUsers(os.Args[2], os.Args[3], seq)
	case "clipcheck": // ořez celosvětových dávek musí dát stejné objekty jako oficiální výřez
		s, err := openStore(os.Args[2])
		must(err)
		from, _ := strconv.ParseInt(os.Args[3], 10, 64)
		to, _ := strconv.ParseInt(os.Args[4], 10, 64)
		if len(os.Args) > 5 {
			s.seg.Meta.UpdatesURL = os.Args[5]
		}
		if s.border() == nil {
			log.Fatal("chybí obrys oblasti")
		}
		// Francouzský zdroj posílá i okolí hranic a zase ho maže, proto se porovnávají uzly uvnitř obrysu.
		load := func(u string, n int64) map[int64]int32 {
			b, err := fetch(u + "/" + seqPath(n) + ".osc.gz")
			must(err)
			z, err := gzip.NewReader(bytes.NewReader(b))
			must(err)
			ed, err := parseOSC(z)
			must(err)
			if u == planetURL {
				ed = s.clip(ed)
			}
			m := map[int64]int32{}
			for _, e := range ed {
				if e.O.T == NODE && !e.Del && s.region.has(e.O.Pt) {
					m[e.O.ID] = max(m[e.O.ID], e.O.Ver)
				}
			}
			return m
		}
		same, miss, extra := 0, 0, 0
		for n := from; n < to; n++ {
			a, b := load(s.seg.Meta.UpdatesURL, n), load(planetURL, n)
			for k, v := range a {
				if b[k] == v {
					same++
				} else {
					miss++
				}
			}
			for k := range b {
				if _, ok := a[k]; !ok {
					extra++
				}
			}
		}
		fmt.Println("uzly uvnitř oblasti: shodných", same, "chybí", miss, "navíc", extra)
	case "stats":
		s, err := openStore(os.Args[2])
		must(err)
		s.buildStats(7)
	case "compact":
		s, err := openStore(os.Args[2])
		must(err)
		must(s.compact())
		fmt.Println("objektů", s.seg.Meta.Objects, "uzlů", s.seg.nodes.n, "delta", len(s.delta))
	}
}

func env(k, d string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return d
}

type devnull struct{}

func (devnull) Write(b []byte) (int, error) { return len(b), nil }
