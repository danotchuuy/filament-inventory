package server

import "sort"

// TypeFind is the answer to "which roll of this type should I use": every
// colour counts, and the rolls that hold enough come in the order they are
// worth reaching for.
type TypeFind struct {
	Type      string  `json:"type"`
	Grams     int     `json:"grams"`
	Verdict   string  `json:"verdict"` // yes, damp, split, unknown, no
	TotalG    int     `json:"total_g"`
	Fits      []Spool `json:"fits"`
	Short     []Spool `json:"short"`
	Unweighed []Spool `json:"unweighed"`
}

// fitRank orders rolls that all hold enough. A dry roll beats one due for
// drying; then one already in the printer, a spool over a bare refill, an
// opened roll over a wrapped one, and last the emptiest, so part-used rolls
// get finished before a fuller one is started.
func fitRank(a, b *Spool) bool {
	for _, c := range [][2]bool{
		{!a.NeedsDry, !b.NeedsDry},
		{a.InPrinter, b.InPrinter},
		{a.Form != "refill", b.Form != "refill"},
		{!a.Sealed, !b.Sealed},
	} {
		if c[0] != c[1] {
			return c[0]
		}
	}
	if *a.RemainingG != *b.RemainingG {
		return *a.RemainingG < *b.RemainingG
	}
	return a.ID < b.ID
}

// findByType picks rolls by material ("PETG") or product line ("PETG
// Matte") alone. With no grams, every weighed roll with filament on it fits.
func findByType(all []Spool, typ string, grams int) TypeFind {
	if grams < 0 {
		grams = 0
	}
	out := TypeFind{Type: typ, Grams: grams, Verdict: "no", Fits: []Spool{}, Short: []Spool{}, Unweighed: []Spool{}}
	for _, sp := range all {
		if !typeMatches(&sp, typ) {
			continue
		}
		switch {
		case sp.RemainingG == nil:
			out.Unweighed = append(out.Unweighed, sp)
		case *sp.RemainingG <= 0:
		case *sp.RemainingG >= grams:
			out.TotalG += *sp.RemainingG
			out.Fits = append(out.Fits, sp)
		default:
			out.TotalG += *sp.RemainingG
			out.Short = append(out.Short, sp)
		}
	}
	sort.Slice(out.Fits, func(i, j int) bool { return fitRank(&out.Fits[i], &out.Fits[j]) })
	sort.Slice(out.Short, func(i, j int) bool { return *out.Short[i].RemainingG > *out.Short[j].RemainingG })
	switch {
	case len(out.Fits) > 0 && !out.Fits[0].NeedsDry:
		out.Verdict = "yes"
	case len(out.Fits) > 0:
		out.Verdict = "damp" // every roll that fits is due for drying
	case len(out.Unweighed) > 0:
		out.Verdict = "unknown"
	case len(out.Short) > 0:
		out.Verdict = "split" // some of the type, but no one roll holds enough
	}
	return out
}
