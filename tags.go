package main

import (
	"errors"
	"strings"
)

// parseTags čte krátký zápis: amenity=cafe|bar, name~pivo, !fee, wheelchair!=no, opening_hours
func parseTags(s string) (fs []*Filter, err error) {
	for _, p := range strings.Split(s, ",") {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		f := &Filter{}
		if i := strings.IndexAny(p, "=~"); i > 0 {
			f.K, f.V = p[:i], p[i+1:]
			f.Op = p[i : i+1]
			if strings.HasSuffix(f.K, "!") {
				f.K, f.Op = f.K[:len(f.K)-1], "!"+f.Op
			}
			if f.Op == "~" || f.Op == "!~" {
				f.Fold = true
			} else if strings.Contains(f.V, "|") {
				l := strings.Split(f.V, "|")
				for i := range l {
					l[i] = quoteRe(l[i])
				}
				f.Op, f.V = strings.Replace(f.Op, "=", "~", 1), "^("+strings.Join(l, "|")+")$"
			}
		} else if strings.HasPrefix(p, "!") {
			f.K, f.Op = p[1:], "!"
		} else {
			f.K = p
		}
		if f.K == "" {
			return nil, errors.New("neplatný filtr „" + p + "“")
		}
		fs = append(fs, f)
	}
	return
}

func quoteRe(s string) string {
	var b strings.Builder
	for _, r := range s {
		if strings.ContainsRune(`\.+*?()|[]{}^$`, r) {
			b.WriteByte('\\')
		}
		b.WriteRune(r)
	}
	return b.String()
}
